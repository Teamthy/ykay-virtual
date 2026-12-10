package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"ykay-virtual/internal/domain/booking"
	"ykay-virtual/internal/service"
	"ykay-virtual/pkg"

	"github.com/google/uuid"
)

// LearningHandler — Learning, Assessment & Reporting surface:
//   - POST /learning/assessments                     (tutor: create quiz)
//   - GET  /learning/assessments?cohort_id=          (student: list published)
//   - POST /learning/assessments/{id}/start          (student: begin attempt)
//   - POST /learning/assessments/{id}/submit         (student: auto-grade)
//   - GET  /learning/assignments/{id}/submissions    (tutor: gradebook)
//   - POST /learning/submissions/{id}/grade          (tutor: score+feedback)
//   - POST /learning/progress-reports                (tutor: write report)
//   - GET  /learning/progress-reports?student_profile_id=  (student/parent)
//   - GET  /admin/analytics                          (admin)
//   - GET  /admin/reports/attendance.csv             (admin export)
//   - GET  /admin/reports/revenue.csv                (admin export)

type LearningHandler struct {
	svc            *service.LearningService
	an             *service.AnalyticsService
	attendance     bookingAttendanceLister
	lessonProgress lessonProgressService
	authz          *ProfileAuthorizer
}

type bookingAttendanceLister interface {
	ListLessonAttendance(ctx context.Context, actorUserID uuid.UUID, isAdmin bool, lessonID uuid.UUID) ([]booking.Attendance, error)
}

// lessonProgressService is the slice of LessonService used for on-demand video
// watch-state tracking (000035).
type lessonProgressService interface {
	RecordLessonProgress(ctx context.Context, lessonID, studentProfileID uuid.UUID, watched bool, positionSeconds int) (*booking.LessonProgress, error)
	GetLessonProgress(ctx context.Context, lessonID, studentProfileID uuid.UUID) (*booking.LessonProgress, error)
	MyLessonProgress(ctx context.Context, studentProfileID uuid.UUID) ([]booking.LessonProgress, error)
}

func NewLearningHandler(svc *service.LearningService, an *service.AnalyticsService, attendance bookingAttendanceLister, authz *ProfileAuthorizer) *LearningHandler {
	return &LearningHandler{svc: svc, an: an, attendance: attendance, authz: authz}
}

// WithLessonProgress wires the on-demand video watch-state service (000035).
func (h *LearningHandler) WithLessonProgress(lp lessonProgressService) *LearningHandler {
	h.lessonProgress = lp
	return h
}

// --- Assessments ---

func (h *LearningHandler) CreateAssessment(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	var req struct {
		TutorProfileID string                            `json:"tutor_profile_id"`
		CohortID       string                            `json:"cohort_id"`
		SubjectID      string                            `json:"subject_id"`
		Title          string                            `json:"title"`
		Instructions   *string                           `json:"instructions"`
		PassThreshold  float64                           `json:"pass_threshold"`
		DueAt          *string                           `json:"due_at"`
		IsDiagnostic   bool                              `json:"is_diagnostic"`
		Questions      []service.AssessmentQuestionInput `json:"questions"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	tutorID, err := h.authz.ResolveApprovedTutor(r.Context(), actor, req.TutorProfileID)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	var cohortID *uuid.UUID
	if req.CohortID != "" {
		id, err := uuid.Parse(req.CohortID)
		if err != nil {
			WriteAppError(w, pkg.BadRequest("cohort_id must be a valid UUID", nil))
			return
		}
		cohortID = &id
	}
	var dueAt *time.Time
	if req.DueAt != nil && *req.DueAt != "" {
		t, err := time.Parse(time.RFC3339, *req.DueAt)
		if err != nil {
			WriteAppError(w, pkg.BadRequest("due_at must be RFC3339", nil))
			return
		}
		dueAt = &t
	}
	var subjectID *uuid.UUID
	if req.SubjectID != "" {
		id, err := uuid.Parse(req.SubjectID)
		if err != nil {
			WriteAppError(w, pkg.BadRequest("subject_id must be a valid UUID", nil))
			return
		}
		subjectID = &id
	}
	a, err := h.svc.CreateAssessment(r.Context(), service.CreateAssessmentInput{
		AuthorUserID:   actor.UserID,
		TutorProfileID: tutorID,
		CohortID:       cohortID,
		SubjectID:      subjectID,
		Title:          req.Title,
		Instructions:   req.Instructions,
		PassThreshold:  req.PassThreshold,
		DueAt:          dueAt,
		IsDiagnostic:   req.IsDiagnostic,
		Questions:      req.Questions,
	})
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusCreated, a, nil)
}

// SetDiagnostic — POST /learning/assessments/{id}/diagnostic { diagnostic } (tutor/admin).
// Marks an assessment as a diagnostic so completing it auto-authors a Plus plan.
func (h *LearningHandler) SetDiagnostic(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	assessmentID, err := ParseUUID(r, "id")
	if err != nil {
		WriteAppError(w, err)
		return
	}
	var req struct {
		Diagnostic bool `json:"diagnostic"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	tutorID := uuid.Nil
	if !actor.IsAdmin {
		if tutorID, err = h.authz.ResolveTutor(r.Context(), actor, ""); err != nil {
			WriteAppError(w, err)
			return
		}
	}
	if err := h.svc.SetDiagnostic(r.Context(), assessmentID, req.Diagnostic, tutorID, actor.IsAdmin); err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]bool{"is_diagnostic": req.Diagnostic}, nil)
}

// ListAssessments — GET /learning/assessments
//   - ?cohort_id=…   → that cohort's published exams (course page)
//   - no cohort_id   → role-aware: tutors get their authored catalogue,
//     students/parents get every published exam across their confirmed
//     cohorts (the exam hub). Admins must pass cohort_id.
func (h *LearningHandler) ListAssessments(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	raw := r.URL.Query().Get("cohort_id")
	if raw != "" {
		cohortID, err := uuid.Parse(raw)
		if err != nil {
			WriteAppError(w, pkg.BadRequest("cohort_id must be a valid UUID", nil))
			return
		}
		list, err := h.svc.ListAssessmentsByCohort(r.Context(), cohortID)
		if err != nil {
			WriteAppError(w, err)
			return
		}
		pkg.WriteSuccess(w, http.StatusOK, list, nil)
		return
	}

	if hasSessionRole(actor.Roles, "TUTOR") {
		tutorID, err := h.authz.ResolveTutor(r.Context(), actor, "")
		if err != nil {
			WriteAppError(w, err)
			return
		}
		list, err := h.svc.ListAssessmentsByTutor(r.Context(), tutorID)
		if err != nil {
			WriteAppError(w, err)
			return
		}
		pkg.WriteSuccess(w, http.StatusOK, list, nil)
		return
	}
	if hasSessionRole(actor.Roles, "STUDENT") || hasSessionRole(actor.Roles, "PARENT") {
		studentID, err := h.authz.ResolveStudent(r.Context(), actor, r.URL.Query().Get("student_profile_id"))
		if err != nil {
			WriteAppError(w, err)
			return
		}
		list, err := h.svc.ListAssessmentsForStudent(r.Context(), studentID)
		if err != nil {
			WriteAppError(w, err)
			return
		}
		pkg.WriteSuccess(w, http.StatusOK, list, nil)
		return
	}
	WriteAppError(w, pkg.BadRequest("cohort_id query param is required for admins", nil))
}

func (h *LearningHandler) StartAssessment(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	assessmentID, err := ParseUUID(r, "id")
	if err != nil {
		WriteAppError(w, err)
		return
	}
	studentID, err := h.authz.ResolveStudent(r.Context(), actor, r.URL.Query().Get("student_profile_id"))
	if err != nil {
		WriteAppError(w, err)
		return
	}
	start, err := h.svc.StartAssessment(r.Context(), studentID, assessmentID)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, start, nil)
}

func (h *LearningHandler) SubmitAssessment(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	assessmentID, err := ParseUUID(r, "id")
	if err != nil {
		WriteAppError(w, err)
		return
	}
	studentID, err := h.authz.ResolveStudent(r.Context(), actor, r.URL.Query().Get("student_profile_id"))
	if err != nil {
		WriteAppError(w, err)
		return
	}
	var req struct {
		Answers []service.AssessmentAnswer `json:"answers"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	result, err := h.svc.SubmitAssessmentForStudent(r.Context(), actor.UserID, studentID, assessmentID, req.Answers)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, result, nil)
}

// --- Grading ---

func (h *LearningHandler) ListSubmissions(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	assignmentID, err := ParseUUID(r, "assignmentId")
	if err != nil {
		WriteAppError(w, err)
		return
	}
	list, err := h.svc.ListSubmissionsByAssignment(r.Context(), actor.UserID, actor.IsAdmin, assignmentID)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, list, nil)
}

func (h *LearningHandler) GradeSubmission(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	submissionID, err := ParseUUID(r, "submissionId")
	if err != nil {
		WriteAppError(w, err)
		return
	}
	var req struct {
		Score    *float64 `json:"score"`
		Feedback *string  `json:"feedback"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	if err := h.svc.GradeSubmission(r.Context(), actor.UserID, actor.IsAdmin, submissionID, req.Score, req.Feedback); err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{"graded": true}, nil)
}

// --- Progress reports ---

func (h *LearningHandler) CreateProgressReport(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	var req struct {
		StudentProfileID string  `json:"student_profile_id"`
		TutorProfileID   string  `json:"tutor_profile_id"`
		CohortID         string  `json:"cohort_id"`
		PeriodStart      string  `json:"period_start"`
		PeriodEnd        string  `json:"period_end"`
		Strengths        *string `json:"strengths"`
		Weaknesses       *string `json:"weaknesses"`
		Recommendations  *string `json:"recommendations"`
		OverallRating    *int    `json:"overall_rating"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	studentID, err := uuid.Parse(req.StudentProfileID)
	if err != nil {
		WriteAppError(w, pkg.BadRequest("student_profile_id must be a valid UUID", nil))
		return
	}
	tutorID, err := h.authz.ResolveApprovedTutor(r.Context(), actor, req.TutorProfileID)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	start, err := time.Parse("2006-01-02", req.PeriodStart)
	if err != nil {
		WriteAppError(w, pkg.BadRequest("period_start must be YYYY-MM-DD", nil))
		return
	}
	end, err := time.Parse("2006-01-02", req.PeriodEnd)
	if err != nil {
		WriteAppError(w, pkg.BadRequest("period_end must be YYYY-MM-DD", nil))
		return
	}
	var cohortID *uuid.UUID
	if req.CohortID != "" {
		id, err := uuid.Parse(req.CohortID)
		if err == nil {
			cohortID = &id
		}
	}
	report, err := h.svc.CreateProgressReport(r.Context(), service.CreateReportInput{
		IsAdmin:          actor.IsAdmin,
		TutorUserID:      actor.UserID,
		StudentProfileID: studentID,
		TutorProfileID:   tutorID,
		CohortID:         cohortID,
		PeriodStart:      start,
		PeriodEnd:        end,
		Strengths:        req.Strengths,
		Weaknesses:       req.Weaknesses,
		Recommendations:  req.Recommendations,
		OverallRating:    req.OverallRating,
	})
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusCreated, report, nil)
}

func (h *LearningHandler) ListProgressReports(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	// Tutor-scoped listing (reports the tutor has written)…
	if raw := r.URL.Query().Get("tutor_profile_id"); raw != "" {
		tutorID, err := h.authz.ResolveTutor(r.Context(), actor, raw)
		if err != nil {
			WriteAppError(w, err)
			return
		}
		list, err := h.svc.ListProgressByTutor(r.Context(), tutorID)
		if err != nil {
			WriteAppError(w, err)
			return
		}
		pkg.WriteSuccess(w, http.StatusOK, list, nil)
		return
	}
	// …a bare TUTOR session lists its own written reports…
	rawStudent := r.URL.Query().Get("student_profile_id")
	if rawStudent == "" && hasSessionRole(actor.Roles, "TUTOR") &&
		!hasSessionRole(actor.Roles, "STUDENT") && !hasSessionRole(actor.Roles, "PARENT") {
		tutorID, err := h.authz.ResolveTutor(r.Context(), actor, "")
		if err != nil {
			WriteAppError(w, err)
			return
		}
		list, err := h.svc.ListProgressByTutor(r.Context(), tutorID)
		if err != nil {
			WriteAppError(w, err)
			return
		}
		pkg.WriteSuccess(w, http.StatusOK, list, nil)
		return
	}
	// …else student/parent-scoped listing (session-resolved learner).
	if rawStudent == "" && !hasSessionRole(actor.Roles, "STUDENT") && !hasSessionRole(actor.Roles, "PARENT") {
		WriteAppError(w, pkg.BadRequest("student_profile_id or tutor_profile_id query param is required", nil))
		return
	}
	studentID, err := h.authz.ResolveStudent(r.Context(), actor, rawStudent)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	list, err := h.svc.ListProgressByStudent(r.Context(), studentID)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, list, nil)
}

// --- Analytics (admin) ---

func (h *LearningHandler) Analytics(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil || !actor.IsAdmin {
		WriteAppError(w, pkg.Forbidden("admin access required"))
		return
	}
	funnel, err := h.an.Funnel(r.Context())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	cohorts, err := h.an.CohortAnalytics(r.Context(), 50)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	revenue, err := h.an.RevenueByProgramme(r.Context(), 50)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{
		"funnel": funnel, "cohorts": cohorts, "revenue": revenue,
	}, nil)
}

// --- CSV exports (FR-24) ---

func (h *LearningHandler) AttendanceCSV(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil || !actor.IsAdmin {
		WriteAppError(w, pkg.Forbidden("admin access required"))
		return
	}
	lessonID, err := uuid.Parse(r.URL.Query().Get("lesson_id"))
	if err != nil {
		WriteAppError(w, pkg.BadRequest("lesson_id query param is required", nil))
		return
	}
	if h.attendance == nil {
		pkg.WriteError(w, http.StatusNotFound, string(pkg.CodeNotFound), "attendance store unavailable", nil)
		return
	}
	rows, err := h.attendance.ListLessonAttendance(r.Context(), actor.UserID, actor.IsAdmin, lessonID)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename=attendance.csv")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("student_profile_id,status,marked_at\n"))
	for _, a := range rows {
		_, _ = w.Write([]byte(a.StudentProfileID.String() + "," + a.Status + "," + a.MarkedAt.Format(time.RFC3339) + "\n"))
	}
}

// RevenueCSV — admin export of revenue grouped by programme (phase 11c).
func (h *LearningHandler) RevenueCSV(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil || !actor.IsAdmin {
		WriteAppError(w, pkg.Forbidden("admin access required"))
		return
	}
	rows, err := h.an.RevenueByProgramme(r.Context(), 1000)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename=revenue.csv")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("programme_id,programme_title,revenue,orders\n"))
	for _, rw := range rows {
		_, _ = fmt.Fprintf(w, "%s,%s,%.2f,%d\n", rw.ProgrammeID, rw.ProgrammeTitle, rw.Revenue, rw.Orders)
	}
}

// --- On-demand video lesson progress (000035) ---

// RecordLessonProgress — POST /learning/lessons/{lessonId}/progress
// {watched, position_seconds}. Resolves the student from the session.
func (h *LearningHandler) RecordLessonProgress(w http.ResponseWriter, r *http.Request) {
	if h.lessonProgress == nil {
		WriteAppError(w, pkg.NotFound("lesson progress is not configured"))
		return
	}
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	lessonID, err := ParseUUID(r, "lessonId")
	if err != nil {
		WriteAppError(w, err)
		return
	}
	studentID, err := h.authz.ResolveStudent(r.Context(), actor, "")
	if err != nil {
		WriteAppError(w, err)
		return
	}
	var req struct {
		Watched         bool `json:"watched"`
		PositionSeconds int  `json:"position_seconds"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	p, err := h.lessonProgress.RecordLessonProgress(r.Context(), lessonID, studentID, req.Watched, req.PositionSeconds)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, p, nil)
}

// GetLessonProgress — GET /learning/lessons/{lessonId}/progress
func (h *LearningHandler) GetLessonProgress(w http.ResponseWriter, r *http.Request) {
	if h.lessonProgress == nil {
		WriteAppError(w, pkg.NotFound("lesson progress is not configured"))
		return
	}
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	lessonID, err := ParseUUID(r, "lessonId")
	if err != nil {
		WriteAppError(w, err)
		return
	}
	studentID, err := h.authz.ResolveStudent(r.Context(), actor, "")
	if err != nil {
		WriteAppError(w, err)
		return
	}
	p, err := h.lessonProgress.GetLessonProgress(r.Context(), lessonID, studentID)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	if p == nil {
		pkg.WriteSuccess(w, http.StatusOK, map[string]any{"watched": false, "position_seconds": 0}, nil)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, p, nil)
}

// MyLessonProgress — GET /me/learning/progress  (LMS completion summary)
func (h *LearningHandler) MyLessonProgress(w http.ResponseWriter, r *http.Request) {
	if h.lessonProgress == nil {
		pkg.WriteSuccess(w, http.StatusOK, []any{}, nil)
		return
	}
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	studentID, err := h.authz.ResolveStudent(r.Context(), actor, r.URL.Query().Get("student_profile_id"))
	if err != nil {
		WriteAppError(w, err)
		return
	}
	list, err := h.lessonProgress.MyLessonProgress(r.Context(), studentID)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, list, nil)
}
