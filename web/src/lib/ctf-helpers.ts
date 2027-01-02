import type { CTFdDownloadedFile, Finding } from "@/lib/types";

export const CTF_CATEGORIES = ["web", "pwn", "crypto", "reverse", "forensics", "misc", "osint"] as const;
export type CTFCategory = (typeof CTF_CATEGORIES)[number];

export interface CTFTaskMeta {
  category: string;
  flagFormat?: string;
  target?: string;
  workspaceDir?: string;
  ctfdChallengeId?: number;
  ctfdChallengeName?: string;
  ctfdUrl?: string;
}

const META_STORAGE_KEY = "artex.ctf.meta.v1";
const CTFD_SESSION_KEY = "artex.ctfd.session.v1";

export function loadCTFTaskMetaMap(): Record<string, CTFTaskMeta> {
  if (typeof window === "undefined") return {};
  try {
    const raw = window.localStorage.getItem(META_STORAGE_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === "object" ? (parsed as Record<string, CTFTaskMeta>) : {};
  } catch {
    return {};
  }
}

export function saveCTFTaskMeta(taskId: string, meta: CTFTaskMeta) {
  if (typeof window === "undefined" || !taskId) return;
  try {
    const all = loadCTFTaskMetaMap();
    all[taskId] = meta;
    window.localStorage.setItem(META_STORAGE_KEY, JSON.stringify(all));
  } catch {
    /* ignore storage quota errors */
  }
}

export function loadCTFdSession<T>(): T | null {
  if (typeof window === "undefined") return null;
  try {
    const raw = window.sessionStorage.getItem(CTFD_SESSION_KEY);
    if (!raw) return null;
    return JSON.parse(raw) as T;
  } catch {
    return null;
  }
}

export function saveCTFdSession(session: unknown | null) {
  if (typeof window === "undefined") return;
  try {
    if (!session) window.sessionStorage.removeItem(CTFD_SESSION_KEY);
    else window.sessionStorage.setItem(CTFD_SESSION_KEY, JSON.stringify(session));
  } catch {
    /* ignore */
  }
}

export function sanitizeCTFSlug(name: string): string {
  const cleaned = name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48);
  return `${cleaned || "challenge"}-${Date.now().toString(36)}`;
}

function escapeRegex(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

const DEFAULT_FLAG_REGEX = /\b(?:flag|CTF|ctf|HTB|picoCTF|ictf|DUCTF|SEKAI|THM|TRYHACKME)\{[A-Za-z0-9_!@#$%^&*()\-+=.,:?/\\~]{3,128}\}/g;

export function extractFlagsFromText(text: string, customFormat?: string): string[] {
  if (!text) return [];
  const found = new Set<string>();
  const matches = text.match(DEFAULT_FLAG_REGEX);
  if (matches) {
    for (const m of matches) found.add(m);
  }
  const prefix = customFormat?.split("{")[0]?.trim();
  if (prefix && /^[A-Za-z0-9_-]{2,24}$/.test(prefix)) {
    const re = new RegExp(`\\b${escapeRegex(prefix)}\\{[^\\s{}]{3,128}\\}`, "g");
    const customMatches = text.match(re);
    if (customMatches) {
      for (const m of customMatches) found.add(m);
    }
  }
  return Array.from(found);
}

export function extractFlagsFromFindings(findings: Finding[], customFormat?: string): string[] {
  const found = new Set<string>();
  for (const f of findings) {
    const blob = [f.name, f.summary, f.evidence, f.report].filter(Boolean).join("\n");
    for (const flag of extractFlagsFromText(blob, customFormat)) {
      found.add(flag);
    }
  }
  return Array.from(found);
}

export function buildCTFPrompt(input: {
  name: string;
  category: string;
  target?: string;
  flagFormat?: string;
  description?: string;
  files?: CTFdDownloadedFile[];
  workspaceDir?: string;
}): { description: string; goal: string } {
  const lines: string[] = [
    `CTF Challenge: ${input.name}`,
    `Category: ${input.category}`,
  ];
  if (input.target?.trim()) {
    lines.push(`Target / Connection Info: ${input.target.trim()}`);
  }
  if (input.flagFormat?.trim()) {
    lines.push(`Expected Flag Format: ${input.flagFormat.trim()}`);
  }
  if (input.workspaceDir && input.files && input.files.length > 0) {
    lines.push(`Challenge Files (under /workspace/${input.workspaceDir}): ${input.files.map((f) => f.name).join(", ")}`);
  } else if (input.workspaceDir) {
    lines.push(`Challenge Files Directory: /workspace/${input.workspaceDir}`);
  }
  if (input.description?.trim()) {
    lines.push("", "Challenge Description / Hints:", input.description.trim());
  }
  const flagHint = input.flagFormat?.trim() || "flag{...}";
  const goal = `Solve the ${input.category} CTF challenge "${input.name}"${input.target?.trim() ? ` targeting ${input.target.trim()}` : ""}. Recover the exact flag matching ${flagHint} and record it clearly in a finding with reproduction evidence.`;
  return { description: lines.join("\n"), goal };
}
