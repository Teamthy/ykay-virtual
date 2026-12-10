"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { loginWithReturn } from "@/lib/safe-next";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Card } from "@/components/ui/card";
import { EmptyState } from "@/components/ui/empty-state";
import { StatusBadge } from "@/components/ui/status-badge";
import { Inbox } from "lucide-react";
import { listNotifications, markAllNotificationsRead, markNotificationRead } from "@/features/messaging/api";
import { useSession } from "@/hooks/useSession";
import { useEffect } from "react";
import { useRouter } from "next/navigation";
import { DashboardPage } from "@/components/dashboard/DashboardPage";


export default function NotificationsPage() {
  const qc = useQueryClient();
  const router = useRouter();
  const { user, isLoading } = useSession();
  const userId = user?.id ?? "";

  useEffect(() => {
    if (!isLoading && !user) router.replace(loginWithReturn());
  }, [isLoading, user, router]);

  const notifs = useQuery({
    queryKey: ["notifications", userId],
    queryFn: () => listNotifications(),
    enabled: !!userId,
    staleTime: 15_000,
    refetchInterval: 30_000,
  });

  const markRead = useMutation({
    mutationFn: (id: string) => markNotificationRead(id),
    onSettled: () => qc.invalidateQueries({ queryKey: ["notifications"] }),
    onError: (e) =>
      toast.error(e instanceof Error ? e.message : "Could not mark the notification as read"),
  });
  const markAll = useMutation({
    mutationFn: () => markAllNotificationsRead(),
    onSettled: () => qc.invalidateQueries({ queryKey: ["notifications"] }),
    onError: (e) =>
      toast.error(e instanceof Error ? e.message : "Could not mark notifications as read"),
  });

  const unread = (notifs.data?.data ?? []).filter((n) => !n.is_read).length;

  return (
    <DashboardPage
      title="Notifications"
      subtitle={unread > 0 ? `${unread} unread` : "You're all caught up"}
      actions={
        unread > 0 ? (
          <Button variant="outline" size="sm" onClick={() => markAll.mutate()} disabled={markAll.isPending}>
            Mark all read
          </Button>
        ) : undefined
      }
    >
      {notifs.isLoading ? (
        <div className="space-y-3">
          <Skeleton className="h-16 w-full" />
          <Skeleton className="h-16 w-full" />
        </div>
      ) : (notifs.data?.data ?? []).length === 0 ? (
        <EmptyState
          icon={<Inbox size={20} />}
          title="No notifications yet"
          description="Booking updates, messages and payment events will appear here."
        />
      ) : (
        <ul className="space-y-2.5">
          {(notifs.data?.data ?? []).map((n) => (
            <li key={n.id}>
              <Card
                className={
                  n.is_read
                    ? "px-5 py-4"
                    : "cursor-pointer border-[#0F2A1A]/30 bg-[#F9F6ED]/50 px-5 py-4 transition-colors hover:bg-[#F9F6ED]/80"
                }
                onClick={() => {
                  if (!n.is_read) markRead.mutate(n.id);
                }}
              >
                <div className="flex items-center justify-between gap-3">
                  <div className="flex min-w-0 items-center gap-2.5">
                    <span
                      className={`h-2 w-2 shrink-0 rounded-full ${n.is_read ? "bg-[#F9F6ED]" : "bg-[#0F2A1A]"}`}
                      aria-hidden="true"
                    />
                    <span className="truncate text-sm font-semibold text-[#0F2A1A]/85">{n.title}</span>
                    {!n.is_read && <StatusBadge label="New" kind="info" />}
                  </div>
                  <span className="shrink-0 text-[10px] text-[#0F2A1A]/65">
                    {new Date(n.created_at).toLocaleString()}
                  </span>
                </div>
                {n.body ? <p className="mt-1 pl-[18px] text-sm text-[#0F2A1A]/70">{n.body}</p> : null}
              </Card>
            </li>
          ))}
        </ul>
      )}
    </DashboardPage>
  );
}
