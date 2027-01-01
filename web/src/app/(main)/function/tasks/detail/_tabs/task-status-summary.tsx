"use client";

import { DownloadIcon } from "lucide-react";

import { StatusBadge } from "@/components/status-badge";
import { Button } from "@/components/ui/button";
import { t } from "@/i18n";
import type { taskSummary } from "@/lib/task-summary";

const reasons = {
  not_recorded: "Not recorded",
  time_limit: "Time limit reached",
  failure: "Execution failed",
  paused: "Paused",
} as const;

export function TaskStatusSummary({ summary }: { summary: ReturnType<typeof taskSummary> }) {
  const { status, stop_reason: reason, coverage } = summary;
  const fraction =
    coverage.state === "unknown"
      ? t("Unknown")
      : t(
          coverage.state === "complete"
            ? "{count} / {total} reviewed (complete)"
            : "{count} / {total} reviewed (partial)",
          {
            count: coverage.reviewed.toLocaleString(),
            total: coverage.total.toLocaleString(),
          },
        );
  const download = () => {
    const blob = new Blob([JSON.stringify(summary, null, 2) + "\n"], { type: "application/json" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `task-${summary.task_id}-status.json`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  };

  return (
    <div
      className="flex flex-wrap items-center gap-x-6 gap-y-3 border-t pt-3 text-sm sm:col-span-2"
      data-task-summary=""
    >
      <StatusBadge domain="task" value={status} dot />
      {reason && (
        <dl>
          <dt className="text-muted-foreground text-xs">{t("Stop reason")}</dt>
          <dd>{t(reasons[reason])}</dd>
        </dl>
      )}
      <dl>
        <dt className="text-muted-foreground text-xs">{t("Coverage")}</dt>
        <dd className="font-medium tabular-nums" data-coverage-state={coverage.state}>
          {fraction}
        </dd>
      </dl>
      <Button type="button" variant="outline" size="sm" className="sm:ms-auto" onClick={download}>
        <DownloadIcon aria-hidden="true" />
        {t("Export status JSON")}
      </Button>
    </div>
  );
}
