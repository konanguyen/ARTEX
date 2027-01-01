"use client";

import { useState } from "react";

import { RefreshCwIcon } from "lucide-react";

import { Button } from "@/components/ui/button";
import { intlLocale, t } from "@/i18n";
import type { RequestTimeouts } from "@/lib/types";

const labels = {
  headers: "Response header timeout",
  idle: "Stream idle timeout",
  cancelled: "Cancelled",
  deadline: "Deadline exceeded",
} as const;

export function RequestDiagnostics({
  timeouts,
  onRefresh,
}: {
  timeouts: RequestTimeouts | undefined;
  onRefresh: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const limit = (seconds: number) =>
    seconds === 0 ? t("Disabled") : t("{seconds}s", { seconds: seconds.toLocaleString(intlLocale) });
  const reload = async () => {
    setBusy(true);
    try {
      await onRefresh();
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="space-y-3 rounded-lg border p-3 text-sm" data-timeout-diagnostics="">
      <div className="flex items-center justify-between gap-2">
        <h3 className="font-semibold">{t("Request timing & interruptions")}</h3>
        <Button type="button" variant="ghost" size="sm" onClick={() => void reload()} disabled={busy}>
          <RefreshCwIcon className={busy ? "animate-spin" : ""} />
          {t("Refresh")}
        </Button>
      </div>
      {timeouts ? (
        <>
          <dl className="grid grid-cols-[1fr_auto] gap-x-2 gap-y-1 tabular-nums">
            <dt className="text-muted-foreground">{t("Wait for response headers")}</dt>
            <dd className="text-end">{limit(timeouts.header_seconds)}</dd>
            <dt className="text-muted-foreground">{t("Stream idle limit")}</dt>
            <dd className="text-end">{limit(timeouts.idle_seconds)}</dd>
          </dl>
          <p className="text-muted-foreground text-xs leading-relaxed">
            {t("Recent in-memory timeouts and cancellations (no prompts, endpoints, or error bodies are stored).")}
          </p>
          {timeouts.recent.length === 0 ? (
            <p className="text-xs">{t("No recent interruptions recorded.")}</p>
          ) : (
            <ol className="max-h-64 divide-y overflow-y-auto text-xs">
              {timeouts.recent.map((item) => (
                <li key={item.at + "-" + item.profile_id} className="space-y-1 py-2">
                  <div className="flex flex-wrap justify-between gap-1">
                    <span className="font-medium">{t(labels[item.reason])}</span>
                    <span className="tabular-nums">
                      {t("{ms} ms", { ms: item.elapsed_ms.toLocaleString(intlLocale) })}
                    </span>
                  </div>
                  <div className="flex flex-wrap gap-x-2 gap-y-1 text-muted-foreground">
                    <time dateTime={item.at}>{new Date(item.at).toLocaleString(intlLocale)}</time>
                    <span>
                      {item.profile_id === "0" ? t("Default") : t("Profile #{id}", { id: item.profile_id })}
                    </span>
                    <span>{item.backup_attempted ? t("Backup attempted") : t("No backup attempted")}</span>
                  </div>
                </li>
              ))}
            </ol>
          )}
        </>
      ) : (
        <p role="alert" className="text-destructive text-sm">
          {t("Failed to load pool status.")}
        </p>
      )}
    </section>
  );
}
