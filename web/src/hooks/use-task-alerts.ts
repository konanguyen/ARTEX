"use client";

import * as React from "react";

import { api } from "@/lib/api";
import { findingAlertKey } from "@/lib/task-alerts";
import type { Finding } from "@/lib/types";

// Unread counter for the task page: new findings are flagged until the user
// views them or opens the Findings tab. State is kept per task in localStorage so
// markers survive refreshes and page navigation.
const POLL_MS = 5000;
const STORAGE_PREFIX = "artex_task_alerts:v1:";

type KindState = {
  initialized: boolean;
  known: number;
  unread: string[];
  viewed: string[];
};

function emptyKind(): KindState {
  return { initialized: false, known: 0, unread: [], viewed: [] };
}

function readKind(value: unknown): KindState {
  if (!value || typeof value !== "object") return emptyKind();
  const raw = value as Record<string, unknown>;
  const strings = (v: unknown) => (Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : []);
  return {
    initialized: raw.initialized === true,
    known: typeof raw.known === "number" && Number.isFinite(raw.known) ? raw.known : 0,
    unread: strings(raw.unread),
    viewed: strings(raw.viewed),
  };
}

function cloneKind(kind: KindState): KindState {
  return { ...kind, unread: [...kind.unread], viewed: [...kind.viewed] };
}

function loadFindingsState(taskId: string): KindState {
  if (typeof window === "undefined") return emptyKind();
  try {
    const raw = window.localStorage.getItem(STORAGE_PREFIX + taskId);
    if (!raw) return emptyKind();
    const parsed = JSON.parse(raw) as Record<string, unknown> | null;
    if (!parsed) return emptyKind();
    return readKind(parsed.findings);
  } catch {
    return emptyKind();
  }
}

function saveFindingsState(taskId: string, findings: KindState) {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(STORAGE_PREFIX + taskId, JSON.stringify({ findings }));
  } catch {
    // Storage can be unavailable (private mode/quota); alerts still work in-memory.
  }
}

function idNumber(id: string): number {
  const n = Number(id);
  return Number.isFinite(n) ? n : 0;
}

function findingID(finding: Finding): string | null {
  const id = findingAlertKey(finding);
  return id === "" ? null : id;
}

export type TaskAlerts = {
  findingsUnread: ReadonlySet<string>;
  findingsUnreadCount: number;
  markFindingViewed: (finding: Finding) => void;
  markAllFindingsViewed: () => void;
};

export function useTaskAlerts(taskId: string): TaskAlerts {
  const stateRef = React.useRef<KindState>(emptyKind());
  const taskRef = React.useRef(taskId);
  const [state, setState] = React.useState<KindState>(emptyKind());

  const publish = React.useCallback(() => {
    saveFindingsState(taskRef.current, stateRef.current);
    setState(cloneKind(stateRef.current));
  }, []);

  const markFindingViewed = React.useCallback(
    (finding: Finding) => {
      const id = findingID(finding);
      if (id === null) return;
      const current = stateRef.current;
      const unread = current.unread.filter((item) => item !== id);
      const viewed = new Set(current.viewed);
      if (idNumber(id) > current.known) viewed.add(id);
      stateRef.current = { ...current, unread, viewed: [...viewed] };
      publish();
    },
    [publish],
  );

  const markAllFindingsViewed = React.useCallback(() => {
    const current = stateRef.current;
    if (current.unread.length === 0) return;
    stateRef.current = { ...current, unread: [] };
    publish();
  }, [publish]);

  React.useEffect(() => {
    let alive = true;
    let inFlight = false;
    taskRef.current = taskId;
    stateRef.current = loadFindingsState(taskId);
    setState(cloneKind(stateRef.current));

    const observe = (ids: string[]) => {
      const current = stateRef.current;
      const present = new Set(ids);
      const maxID = ids.reduce((max, id) => Math.max(max, idNumber(id)), 0);
      if (!current.initialized) {
        stateRef.current = { initialized: true, known: maxID, unread: [], viewed: [] };
        return;
      }
      const alreadyViewed = new Set(current.viewed);
      const unread = new Set(current.unread);
      for (const id of ids) {
        if (idNumber(id) > current.known && !alreadyViewed.has(id)) unread.add(id);
      }
      for (const id of [...unread]) {
        if (!present.has(id)) unread.delete(id);
      }
      const known = Math.max(current.known, maxID);
      stateRef.current = {
        initialized: true,
        known,
        unread: [...unread],
        viewed: current.viewed.filter((id) => idNumber(id) > known),
      };
    };

    const load = async () => {
      if (!taskId || inFlight || document.hidden) return;
      inFlight = true;
      try {
        const findings = await api.findings(taskId).catch(() => null);
        if (!alive || !findings) return;
        const ids = findings
          .filter((f) => f.task_id === taskId || f.inherited)
          .map(findingID)
          .filter((id): id is string => id !== null);
        observe(ids);
        publish();
      } finally {
        inFlight = false;
      }
    };

    if (taskId) void load();
    const timer = setInterval(() => void load(), POLL_MS);
    const onVisible = () => {
      if (!document.hidden) void load();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      alive = false;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [taskId, publish]);

  const findingsUnread = React.useMemo(() => new Set(state.unread), [state.unread]);

  return {
    findingsUnread,
    findingsUnreadCount: findingsUnread.size,
    markFindingViewed,
    markAllFindingsViewed,
  };
}
