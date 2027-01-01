import type { Finding } from "@/lib/types";

// Stable unread key for a finding. The standalone finding handle is what the task
// Findings list links to; older in-task nodes without one fall back to the
// exploration node id.
export function findingAlertKey(finding: Finding): string {
  const id = finding.finding_id ?? finding.id;
  return id === undefined || id === null ? "" : String(id);
}
