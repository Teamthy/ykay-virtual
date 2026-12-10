// AppShell session handling: an expired session, a failed session lookup and
// a wrong-role visitor must each get their own state - never an empty console
// ("Good morning, there") and never a false "Admin access required".

import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

const replace = vi.fn();
let pathname = "/dashboard";
vi.mock("next/navigation", () => ({
  useRouter: () => ({ replace, push: vi.fn(), back: vi.fn(), refresh: vi.fn(), prefetch: vi.fn() }),
  usePathname: () => pathname,
  useSearchParams: () => new URLSearchParams(),
}));

import { AppShell } from "@/components/layout/AppShell";
import AdminLayout from "@/app/admin/layout";
import { apiFetchSSR } from "@/lib/server-api";

type Me = { status: number; body: unknown };
let me: Me;
const user = (roles: string[]) => ({
  status: 200,
  body: { data: { id: "u1", email: "ada@example.com", first_name: "Ada", roles, onboarded: true } },
});
const signedOut: Me = { status: 401, body: { error: { code: "UNAUTHORIZED", message: "no session" } } };
const serverDown: Me = { status: 503, body: { error: { code: "INTERNAL", message: "upstream down" } } };

const server = setupServer(
  http.get("/api/v1/auth/me", () => HttpResponse.json(me.body as object, { status: me.status })),
  http.get("/api/v1/auth/me/context", () => HttpResponse.json({ data: {} })),
  http.get("/api/v1/notifications/unread-count", () => HttpResponse.json({ data: { count: 0 } })),
  http.get("/api/v1/*", () => HttpResponse.json({ data: null })),
);

beforeAll(() => server.listen({ onUnhandledRequest: "bypass" }));
afterAll(() => server.close());
beforeEach(() => {
  replace.mockReset();
  pathname = "/dashboard";
  window.history.replaceState({}, "", "/dashboard?tab=payments");
});
afterEach(() => server.resetHandlers());

function renderIn(ui: React.ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={qc}>{ui}</QueryClientProvider>);
}

describe("AppShell", () => {
  it("renders the console for a signed-in user with the right role", async () => {
    me = user(["PARENT"]);
    renderIn(
      <AppShell variant="parent">
        <p>parent console</p>
      </AppShell>,
    );
    expect(await screen.findByText("parent console")).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByRole("heading", { level: 1 }).textContent).toMatch(/Ada/),
    );
    expect(replace).not.toHaveBeenCalled();
  });

  it("expired session: no console, redirect to /login with a return target", async () => {
    me = signedOut;
    renderIn(
      <AppShell variant="parent">
        <p>parent console</p>
      </AppShell>,
    );
    expect(await screen.findByText(/Redirecting to sign in/i)).toBeInTheDocument();
    expect(screen.queryByText("parent console")).not.toBeInTheDocument();
    expect(screen.queryByText(/there/)).not.toBeInTheDocument();
    await waitFor(
      () =>
        expect(replace).toHaveBeenCalledWith(
          `/login?next=${encodeURIComponent("/dashboard?tab=payments")}`,
        ),
      { timeout: 4000 },
    );
  });

  it("session lookup failed: says so and offers Retry (not a signed-out redirect)", async () => {
    me = serverDown;
    renderIn(
      <AppShell variant="parent">
        <p>parent console</p>
      </AppShell>,
    );
    expect(await screen.findByText(/couldn.t reach the server/i, {}, { timeout: 4000 })).toBeInTheDocument();
    expect(screen.queryByText("parent console")).not.toBeInTheDocument();
    expect(replace).not.toHaveBeenCalled();

    // Server recovers -> Retry loads the console.
    me = user(["PARENT"]);
    await userEvent.click(screen.getByRole("button", { name: /retry/i }));
    expect(await screen.findByText("parent console", {}, { timeout: 4000 })).toBeInTheDocument();
  });

  it("wrong role: a student on the tutor console is sent to the student dashboard", async () => {
    me = user(["STUDENT"]);
    pathname = "/tutor-dashboard";
    renderIn(
      <AppShell variant="tutor">
        <p>tutor console</p>
      </AppShell>,
    );
    await waitFor(() => expect(replace).toHaveBeenCalledWith("/student-dashboard"));
    expect(screen.queryByText("tutor console")).not.toBeInTheDocument();
  });

  it("admins may view any console", async () => {
    me = user(["SUPER_ADMIN"]);
    renderIn(
      <AppShell variant="tutor">
        <p>tutor console</p>
      </AppShell>,
    );
    expect(await screen.findByText("tutor console")).toBeInTheDocument();
    expect(replace).not.toHaveBeenCalled();
  });
});

describe("Admin layout", () => {
  it("a server error is NOT shown as 'Admin access required'", async () => {
    me = serverDown;
    renderIn(
      <AdminLayout>
        <p>admin console</p>
      </AdminLayout>,
    );
    expect(await screen.findByText(/couldn.t reach the server/i, {}, { timeout: 4000 })).toBeInTheDocument();
    expect(screen.queryByText(/Admin access required/i)).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: /retry/i })).toBeInTheDocument();
  });

  it("a signed-in non-admin sees access required", async () => {
    me = user(["PARENT"]);
    renderIn(
      <AdminLayout>
        <p>admin console</p>
      </AdminLayout>,
    );
    expect(await screen.findByText(/Admin access required/i)).toBeInTheDocument();
    expect(screen.queryByText("admin console")).not.toBeInTheDocument();
  });

  it("an expired session redirects to sign in", async () => {
    me = signedOut;
    renderIn(
      <AdminLayout>
        <p>admin console</p>
      </AdminLayout>,
    );
    expect(await screen.findByText(/Redirecting to sign in/i)).toBeInTheDocument();
    await waitFor(() => expect(replace).toHaveBeenCalledWith(expect.stringMatching(/^\/login\?next=/)), {
      timeout: 4000,
    });
  });
});

describe("apiFetchSSR carries the HTTP status", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("404 and 503 are distinguishable", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) =>
        new Response("{}", { status: String(input).includes("gone") ? 404 : 503 }),
      ),
    );
    await expect(apiFetchSSR("/tutors/gone")).rejects.toMatchObject({ name: "ApiError", status: 404 });
    await expect(apiFetchSSR("/tutors/ada")).rejects.toMatchObject({ name: "ApiError", status: 503 });
  });
});
