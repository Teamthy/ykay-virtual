"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { StatusBadge, statusKindFor } from "@/components/ui/status-badge";
import { EmptyState } from "@/components/ui/empty-state";
import { Modal } from "@/components/ui/modal";
import { BadgeCheck } from "lucide-react";
import {
  adminAction,
  getVettingProfile,
  listVettingQueue,
  reviewDocument,
  type AdminAction,
} from "@/features/vetting/api";
import { setTutorPublic } from "@/features/admin/api";
import type { ProfileDetail, TutorProfile, TutorStatus } from "@/features/vetting/types";

const STATUSES: TutorStatus[] = ["SUBMITTED", "UNDER_REVIEW", "INTERVIEW", "VERIFICATION", "HOLD", "APPROVED", "REJECTED"];

const STATUS_LABEL: Record<string, string> = {
  SUBMITTED: "Submitted",
  UNDER_REVIEW: "Under review",
  INTERVIEW: "Interview",
  VERIFICATION: "Verification",
  HOLD: "On hold",
  APPROVED: "Approved",
  REJECTED: "Rejected",
  SUSPENDED: "Suspended",
  DRAFT: "Draft",
};

export default function AdminVettingPage() {
  const [status, setStatus] = useState<string>("SUBMITTED");
  const [selected, setSelected] = useState<string | null>(null);

  const queue = useQuery({
    queryKey: ["admin", "vetting", "queue", status],
    queryFn: async () => {
      const res = await listVettingQueue(status, 1);
      return res.data;
    },
    staleTime: 15_000,
  });

  const detail = useQuery({
    queryKey: ["admin", "vetting", "profile", selected],
    queryFn: async () => (selected ? getVettingProfile(selected) : null),
    enabled: !!selected,
    staleTime: 10_000,
  });

  return (
    <div className="space-y-6">
      <div className="flex items-center justify-between mb-2">
        <div>
          <h1 className="text-3xl font-extrabold">Tutor vetting queue</h1>
          <p className="text-[#0F2A1A]/65 text-sm mt-1">
            Review applications: documents, competency results, and full transition history.
          </p>
        </div>
      </div>

      <div className="flex gap-2 flex-wrap mb-6">
        {STATUSES.map((s) => (
          <button
            key={s}
            onClick={() => setStatus(s)}
            className={`rounded-full px-4 py-2 text-xs font-semibold transition-colors ${
              status === s ? "bg-[#D6FF57] text-[#0F2A1A]" : "bg-[#F9F6ED] text-[#0F2A1A]/70 hover:bg-[#F9F6ED]"
            }`}
          >
            {STATUS_LABEL[s]}
          </button>
        ))}
      </div>

      {queue.isLoading ? (
        <div className="space-y-3">
          <Skeleton className="h-16 w-full" />
          <Skeleton className="h-16 w-full" />
        </div>
      ) : (queue.data?.length ?? 0) === 0 ? (
        <EmptyState
          icon={<BadgeCheck size={20} />}
          title="No applications in this state"
          description="Applications move through profile → subjects → documents → interview → verification → approval."
        />
      ) : (
        <div className="grid lg:grid-cols-[0.9fr_1.1fr] gap-8 items-start">
          <ul className="space-y-3">
            {queue.data?.map((p: TutorProfile) => (
              <li key={p.id}>
                <button
                  onClick={() => setSelected(p.id)}
                  className={`w-full text-left border rounded-2xl p-4 transition-colors ${
                    selected === p.id ? "border-[#0F2A1A] bg-[#0F2A1A]/5" : "hover:border-black/10"
                  }`}
                >
                  <div className="flex items-center justify-between">
                    <span className="font-bold">{p.display_name}</span>
                    <StatusBadge label={STATUS_LABEL[p.status] ?? p.status} kind={statusKindFor(p.status)} />
                  </div>
                  <p className="text-xs text-[#0F2A1A]/65 mt-1">
                    {p.years_experience} yrs · {p.headline ?? p.slug} · ranking {p.ranking_score.toFixed(1)}
                  </p>
                </button>
              </li>
            ))}
          </ul>

          <div>{selected && detail.data && <Dossier detail={detail.data} onChanged={() => void queue.refetch()} />}</div>
        </div>
      )}
    </div>
  );
}

function Dossier({
  detail,
  onChanged,
}: {
  detail: ProfileDetail;
  onChanged: () => void;
}) {
  const qc = useQueryClient();
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState<string | null>(null);

  const act = useMutation({
    mutationFn: async ({ action, r }: { action: AdminAction; r?: string }) => {
      await adminAction(detail.profile.id, action, r ?? reason);
    },
    onSuccess: () => {
      setReason("");
      qc.invalidateQueries({ queryKey: ["admin", "vetting"] });
      onChanged();
    },
    onError: (e) =>
      toast.error(e instanceof Error ? e.message : "Could not apply that action"),
  });

  const [rejecting, setRejecting] = useState<{ docId: string; name: string } | null>(null);
  const [rejectReason, setRejectReason] = useState("");
  const [rejectError, setRejectError] = useState<string | null>(null);

  const pubMut = useMutation({
    mutationFn: async ({ id, isPublic }: { id: string; isPublic: boolean }) => {
      await setTutorPublic(id, isPublic);
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["admin", "vetting"] });
      onChanged();
    },
    onError: (e) =>
      toast.error(e instanceof Error ? e.message : "Could not change the tutor's visibility"),
  });

  const reviewDoc = useMutation({
    mutationFn: async ({ docId, approve, r }: { docId: string; approve: boolean; r?: string }) => {
      await reviewDocument(docId, approve, r ?? "");
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["admin", "vetting"] });
      onChanged();
    },
    onError: (e) =>
      toast.error(e instanceof Error ? e.message : "Could not review the document"),
  });

  const p = detail.profile;
  const actionable = ["SUBMITTED", "UNDER_REVIEW", "INTERVIEW", "VERIFICATION", "HOLD"].includes(p.status);

  return (
    <div className="border rounded-2xl p-6 space-y-6">
      <div>
        <h2 className="text-xl font-bold">{p.display_name}</h2>
        <p className="text-sm text-[#0F2A1A]/65">{p.headline}</p>
        <p className="text-sm text-[#0F2A1A]/70 mt-2">{p.bio}</p>
        <dl className="mt-3 grid grid-cols-2 gap-2 text-xs">
          <div><dt className="text-[#0F2A1A]/65">Experience</dt><dd className="font-semibold">{p.years_experience} years</dd></div>
          <div><dt className="text-[#0F2A1A]/65">Rate</dt><dd className="font-semibold">{p.currency} {p.hourly_rate_min?.toLocaleString()}/hr</dd></div>
          <div><dt className="text-[#0F2A1A]/65">Online</dt><dd className="font-semibold">{p.accepts_online ? "Yes" : "No"}</dd></div>
          <div><dt className="text-[#0F2A1A]/65">In person</dt><dd className="font-semibold">{p.accepts_in_person ? "Yes" : "No"}</dd></div>
        </dl>
      </div>

      {/* Documents */}
      <section>
        <h3 className="font-bold text-sm mb-2">Documents</h3>
        <ul className="space-y-2">
          {detail.documents.map((d) => (
            <li key={d.id} className="flex items-center justify-between gap-2 border rounded-xl px-4 py-2 text-sm">
              <span>
                {d.type} - {d.file_name}
                <StatusBadge label={d.status} kind={statusKindFor(d.status)} />
                {d.rejection_reason ? <span className="block text-xs text-red-600">{d.rejection_reason}</span> : null}
              </span>
              {d.status === "PENDING" && (
                <span className="flex gap-2">
                  <Button size="sm" variant="default" disabled={reviewDoc.isPending}
                    onClick={() => reviewDoc.mutate({ docId: d.id, approve: true })}>Approve</Button>
                  <Button size="sm" variant="outline" disabled={reviewDoc.isPending}
                    onClick={() => { setRejecting({ docId: d.id, name: d.file_name }); setRejectReason(""); setRejectError(null); }}>Reject</Button>
                </span>
              )}
            </li>
          ))}
        </ul>
      </section>

      {/* Competency */}
      <section>
        <h3 className="font-bold text-sm mb-2">Competency results</h3>
        {detail.competency.length === 0 ? (
          <p className="text-sm text-[#0F2A1A]/65">No assessments yet.</p>
        ) : (
          <ul className="space-y-1 text-sm">
            {detail.competency.map((c) => (
              <li key={c.id} className="flex justify-between border-b pb-1">
                <span>Subject quiz</span>
                <span className={c.passed ? "text-green-700 font-semibold" : "text-amber-700"}>
                  {c.score}/{c.max_score} {c.passed ? "PASSED" : "FAILED"}
                  {c.expires_at ? ` · valid to ${c.expires_at.slice(0, 10)}` : ""}
                </span>
              </li>
            ))}
          </ul>
        )}
      </section>

      {/* Timeline */}
      <section>
        <h3 className="font-bold text-sm mb-2">Timeline</h3>
        <ol className="space-y-2 text-xs border-l border-black/10 pl-4">
          {detail.events.map((e) => (
            <li key={e.id} className="relative">
              <span className="absolute -left-[21px] top-1 h-2 w-2 rounded-full bg-[#0F2A1A]" />
              <span className="font-semibold">{e.from_status ?? "-"} → {e.to_status}</span>
              <span className="text-[#0F2A1A]/65"> · {new Date(e.created_at).toLocaleString()}</span>
              {e.notes ? <p className="text-[#0F2A1A]/65">{e.notes}</p> : null}
            </li>
          ))}
        </ol>
      </section>

      {/* Actions */}
      <Modal
        open={rejecting !== null}
        onClose={() => setRejecting(null)}
        title="Reject document"
        description={rejecting ? `Rejecting ${rejecting.name}` : undefined}
        footer={
          <div className="flex justify-end gap-3">
            <Button variant="outline" onClick={() => setRejecting(null)}>Cancel</Button>
            <Button
              variant="default"
              disabled={!rejectReason.trim() || reviewDoc.isPending}
              onClick={() => {
                if (!rejecting) return;
                if (!rejectReason.trim()) { setRejectError("A rejection reason is required"); return; }
                reviewDoc.mutate({ docId: rejecting.docId, approve: false, r: rejectReason.trim() });
                setRejecting(null);
              }}
            >
              {reviewDoc.isPending ? "Rejecting…" : "Reject document"}
            </Button>
          </div>
        }
      >
        <label className="block text-sm">
          <span className="font-semibold text-[#0F2A1A]/75">Rejection reason *</span>
          <textarea
            value={rejectReason}
            onChange={(e) => { setRejectReason(e.target.value); setRejectError(null); }}
            rows={3}
            placeholder="e.g. Document is blurry or expired - please re-upload a clear copy."
            className="mt-1 w-full rounded-xl border border-black/10 px-4 py-2.5 text-sm focus:ring-2 focus:ring-[#D6FF57]/30 focus:border-[#D6FF57] focus:outline-none"
          />
        </label>
        {rejectError && <p className="mt-2 text-xs text-red-600">{rejectError}</p>}
        <p className="mt-3 text-xs text-[#0F2A1A]/65">The tutor will see this reason and can re-upload.</p>
      </Modal>

      {actionable && (
        <section className="border-t pt-4 space-y-3">
          <div className="flex flex-wrap gap-2">
            {p.status === "SUBMITTED" && (
              <Button size="sm" disabled={act.isPending} onClick={() => act.mutate({ action: "review" })}>Start review</Button>
            )}
            {p.status === "UNDER_REVIEW" && (
              <Button size="sm" disabled={act.isPending} onClick={() => act.mutate({ action: "interview" })}>Move to interview</Button>
            )}
            {p.status === "INTERVIEW" && (
              <Button size="sm" disabled={act.isPending} onClick={() => act.mutate({ action: "verify" })}>Move to verification</Button>
            )}
            {p.status === "VERIFICATION" && (
              <Button size="sm" variant="gold" disabled={act.isPending} onClick={() => act.mutate({ action: "approve" })}>
                Approve & publish
              </Button>
            )}
            {p.status === "HOLD" && (
              <Button size="sm" disabled={act.isPending} onClick={() => act.mutate({ action: "review" })}>Resume review</Button>
            )}
          </div>
          <div className="flex gap-2 items-center">
            <input
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              placeholder="Reason (required for reject)"
              className="flex-1 rounded-xl border border-black/10 px-3 py-2 text-sm"
            />
            <Button size="sm" variant="outline" disabled={act.isPending} onClick={() => act.mutate({ action: "hold", r: reason || "paused" })}>
              Hold
            </Button>
            <Button size="sm" variant="default" disabled={act.isPending || !reason.trim()}
              onClick={() => act.mutate({ action: "reject", r: reason })}>
              Reject
            </Button>
          </div>
          {busy ? <p className="text-xs text-[#0F2A1A]/65">Working…</p> : null}
        </section>
      )}

      {p.status === "APPROVED" && (
        <section className="border-t pt-4">
          <p className="text-xs text-[#0F2A1A]/65 mb-2">
            Marketplace visibility — a tutor only appears in public search when{" "}
            <code className="text-[10px] bg-[#F9F6ED] px-1 rounded">is_public = true</code>.
          </p>
          <div className="flex items-center gap-2">
            <span className="text-sm font-medium text-[#0F2A1A]/75">
              {p.is_public ? "Visible on the public marketplace" : "Hidden from the public marketplace"}
            </span>
            <Button
              size="sm"
              variant={p.is_public ? "outline" : "gold"}
              disabled={pubMut.isPending}
              onClick={() => pubMut.mutate({ id: p.id, isPublic: !p.is_public })}
            >
              {p.is_public ? "Hide" : "Make public (is_public = true)"}
            </Button>
          </div>
        </section>
      )}
    </div>
  );
}
