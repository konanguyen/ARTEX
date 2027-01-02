"use client";

import * as React from "react";
import Link from "next/link";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  CheckCircle2Icon,
  CopyIcon,
  ExternalLinkIcon,
  FileArchiveIcon,
  FlagIcon,
  Loader2Icon,
  LogInIcon,
  LogOutIcon,
  PauseIcon,
  PlayIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  SendIcon,
  SquareIcon,
  UploadIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useQueryState } from "@/hooks/use-query-state";
import { t } from "@/i18n";
import { api } from "@/lib/api";
import {
  buildCTFPrompt,
  CTF_CATEGORIES,
  extractFlagsFromFindings,
  loadCTFdSession,
  loadCTFTaskMetaMap,
  sanitizeCTFSlug,
  saveCTFdSession,
  saveCTFTaskMeta,
} from "@/lib/ctf-helpers";
import { POLL } from "@/lib/query/client";
import type { CTFdChallengeSummary, CTFdSession, Finding, Task } from "@/lib/types";
import { cn } from "@/lib/utils";

const STATUS_BADGE: Record<string, string> = {
  created: "border-muted-foreground/40 bg-muted text-muted-foreground",
  queued: "border-muted-foreground/40 bg-muted text-muted-foreground",
  running: "border-sky-500/40 bg-sky-500/10 text-sky-600 dark:text-sky-400",
  paused: "border-amber-500/40 bg-amber-500/10 text-amber-600 dark:text-amber-400",
  done: "border-emerald-500/40 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400",
  failed: "border-destructive/40 bg-destructive/10 text-destructive",
  timeout: "border-amber-500/40 bg-amber-500/10 text-amber-600 dark:text-amber-400",
};

export default function CTFPage() {
  const qc = useQueryClient();
  const [tab, setTab] = useQueryState("tab", "board", ["board", "ctfd"]);
  const [launchOpen, setLaunchOpen] = React.useState(false);

  // Local metadata map (category, flagFormat, ctfdChallengeId)
  const [metaMap, setMetaMap] = React.useState(() => loadCTFTaskMetaMap());
  const refreshMeta = React.useCallback(() => setMetaMap(loadCTFTaskMetaMap()), []);

  // CTFd session persisted in sessionStorage (tokens/passwords never stored in browser)
  const [ctfdSession, setCTFdSession] = React.useState<CTFdSession | null>(() => loadCTFdSession<CTFdSession>());
  const updateSession = React.useCallback((s: CTFdSession | null) => {
    setCTFdSession(s);
    saveCTFdSession(s);
  }, []);

  // Queries
  const tasksQuery = useQuery({
    queryKey: ["tasks"],
    queryFn: () => api.tasks(),
    ...POLL,
    refetchInterval: 5000,
  });

  const findingsQuery = useQuery({
    queryKey: ["ctf-findings"],
    queryFn: () => api.findings(),
    ...POLL,
    refetchInterval: 5000,
  });

  const ctfTasks = React.useMemo(
    () => (tasksQuery.data?.tasks ?? []).filter((task) => task.task_mode === "ctf"),
    [tasksQuery.data],
  );

  const findingsByTask = React.useMemo(() => {
    const map = new Map<string, Finding[]>();
    for (const f of findingsQuery.data ?? []) {
      if (!f.task_id) continue;
      const list = map.get(f.task_id) ?? [];
      list.push(f);
      map.set(f.task_id, list);
    }
    return map;
  }, [findingsQuery.data]);

  const flagsByTask = React.useMemo(() => {
    const map = new Map<string, string[]>();
    for (const task of ctfTasks) {
      const meta = metaMap[task.id];
      const flags = extractFlagsFromFindings(findingsByTask.get(task.id) ?? [], meta?.flagFormat);
      if (flags.length > 0) map.set(task.id, flags);
    }
    return map;
  }, [ctfTasks, findingsByTask, metaMap]);

  const stats = React.useMemo(() => {
    let solving = 0;
    let finished = 0;
    let withFlags = 0;
    for (const task of ctfTasks) {
      if (task.status === "running" || task.status === "queued") solving++;
      if (task.status === "done" || task.status === "failed" || task.status === "timeout") finished++;
      if ((flagsByTask.get(task.id)?.length ?? 0) > 0) withFlags++;
    }
    return { total: ctfTasks.length, solving, withFlags, finished };
  }, [ctfTasks, flagsByTask]);

  // Task control mutation
  const controlMut = useMutation({
    mutationFn: ({ id, action }: { id: string; action: "pause" | "resume" }) => api.controlTask(id, action),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["tasks"] });
    },
    onError: (e) => toast.error(e.message),
  });

  // Submit extracted flag to CTFd directly from Board
  const boardSubmitMut = useMutation({
    mutationFn: async ({ challengeId, flag }: { challengeId: number; flag: string }) => {
      if (!ctfdSession) throw new Error(t("Sign in to CTFd first"));
      return api.ctfdSubmitFlag({ session_id: ctfdSession.session_id, challenge_id: challengeId, submission: flag });
    },
    onSuccess: (res) => {
      if (res.status === "correct" || res.status === "already_solved") {
        toast.success(res.message || t("Flag accepted ({status})", { status: res.status }));
        void qc.invalidateQueries({ queryKey: ["ctfd-challenges"] });
      } else {
        toast.warning(res.message || t("CTFd response: {status}", { status: res.status }));
      }
    },
    onError: (e) => toast.error(e.message),
  });

  return (
    <div className="flex flex-col gap-6 p-4 md:p-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <FlagIcon className="size-5 text-primary" />
            <h1 className="font-semibold text-2xl tracking-tight">{t("CTF Solver")}</h1>
            {ctfdSession && (
              <Badge variant="outline" className="border-emerald-500/40 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400">
                CTFd: {ctfdSession.username || ctfdSession.url}
              </Badge>
            )}
          </div>
          <p className="mt-1 text-muted-foreground text-sm">
            {t("Launch isolated CTF challenges, extract flags from findings, and fetch or submit challenges on CTFd.")}
          </p>
        </div>
        <Button onClick={() => setLaunchOpen(true)}>
          <PlusIcon />
          {t("New CTF Challenge")}
        </Button>
      </div>

      <Tabs value={tab} onValueChange={setTab} className="w-full">
        <TabsList>
          <TabsTrigger value="board">
            {t("CTF Board")}
            {ctfTasks.length > 0 && (
              <Badge variant="secondary" className="ml-1.5 px-1.5 py-0 text-xs">
                {ctfTasks.length}
              </Badge>
            )}
          </TabsTrigger>
          <TabsTrigger value="ctfd">
            CTFd
            {ctfdSession && <span className="ml-1.5 size-2 rounded-full bg-emerald-500" />}
          </TabsTrigger>
        </TabsList>

        <TabsContent value="board" className="mt-4 space-y-4">
          <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="font-medium text-muted-foreground text-xs">{t("Total Challenges")}</CardTitle>
              </CardHeader>
              <CardContent>
                <div className="font-semibold text-2xl">{stats.total}</div>
              </CardContent>
            </Card>
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="font-medium text-muted-foreground text-xs">{t("Solving")}</CardTitle>
              </CardHeader>
              <CardContent>
                <div className="font-semibold text-2xl text-sky-600 dark:text-sky-400">{stats.solving}</div>
              </CardContent>
            </Card>
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="font-medium text-muted-foreground text-xs">{t("Flags Found")}</CardTitle>
              </CardHeader>
              <CardContent>
                <div className="font-semibold text-2xl text-emerald-600 dark:text-emerald-400">{stats.withFlags}</div>
              </CardContent>
            </Card>
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="font-medium text-muted-foreground text-xs">{t("Finished")}</CardTitle>
              </CardHeader>
              <CardContent>
                <div className="font-semibold text-2xl">{stats.finished}</div>
              </CardContent>
            </Card>
          </div>

          {tasksQuery.isLoading ? (
            <div className="flex items-center justify-center py-12 text-muted-foreground text-sm">
              <Loader2Icon className="mr-2 size-4 animate-spin" />
              {t("Loading CTF tasks…")}
            </div>
          ) : ctfTasks.length === 0 ? (
            <Card>
              <CardContent className="flex flex-col items-center justify-center gap-3 py-12 text-center">
                <FlagIcon className="size-8 text-muted-foreground/60" />
                <div className="space-y-1">
                  <p className="font-medium text-sm">{t("No CTF challenges yet")}</p>
                  <p className="text-muted-foreground text-xs">
                    {t("Create a CTF challenge manually or sign in to CTFd in the CTFd tab to fetch challenges.")}
                  </p>
                </div>
                <div className="flex gap-2">
                  <Button size="sm" onClick={() => setLaunchOpen(true)}>
                    <PlusIcon />
                    {t("New CTF Challenge")}
                  </Button>
                  <Button size="sm" variant="outline" onClick={() => setTab("ctfd")}>
                    {t("Open CTFd")}
                  </Button>
                </div>
              </CardContent>
            </Card>
          ) : (
            <div className="grid gap-3 md:grid-cols-2">
              {ctfTasks.map((task) => {
                const meta = metaMap[task.id];
                const flags = flagsByTask.get(task.id) ?? [];
                const canSubmitCTFd = Boolean(ctfdSession && meta?.ctfdChallengeId);
                return (
                  <CTFTaskCard
                    key={task.id}
                    task={task}
                    category={meta?.category}
                    ctfdName={meta?.ctfdChallengeName}
                    flags={flags}
                    canSubmitCTFd={canSubmitCTFd}
                    busy={controlMut.isPending || boardSubmitMut.isPending}
                    onControl={(action) => controlMut.mutate({ id: task.id, action })}
                    onSubmitFlag={(flag) => {
                      if (meta?.ctfdChallengeId) {
                        boardSubmitMut.mutate({ challengeId: meta.ctfdChallengeId, flag });
                      }
                    }}
                  />
                );
              })}
            </div>
          )}
        </TabsContent>

        <TabsContent value="ctfd" className="mt-4">
          <CTFdPanel
            session={ctfdSession}
            onSessionChange={updateSession}
            onTaskCreated={() => {
              refreshMeta();
              void qc.invalidateQueries({ queryKey: ["tasks"] });
              setTab("board");
            }}
          />
        </TabsContent>
      </Tabs>

      <QuickLaunchSheet
        open={launchOpen}
        onOpenChange={setLaunchOpen}
        onCreated={() => {
          refreshMeta();
          void qc.invalidateQueries({ queryKey: ["tasks"] });
          setTab("board");
        }}
      />
    </div>
  );
}

function CTFTaskCard({
  task,
  category,
  ctfdName,
  flags,
  canSubmitCTFd,
  busy,
  onControl,
  onSubmitFlag,
}: {
  task: Task;
  category?: string;
  ctfdName?: string;
  flags: string[];
  canSubmitCTFd: boolean;
  busy: boolean;
  onControl: (action: "pause" | "resume") => void;
  onSubmitFlag: (flag: string) => void;
}) {
  const statusCls = STATUS_BADGE[task.status] ?? STATUS_BADGE.stopped;
  return (
    <Card>
      <CardHeader className="pb-2">
        <div className="flex items-start justify-between gap-2">
          <div className="min-w-0 space-y-1">
            <Link
              href={`/function/tasks/detail?id=${encodeURIComponent(task.id)}`}
              className="block truncate font-semibold text-base hover:underline"
            >
              {task.name || ctfdName || task.id}
            </Link>
            <div className="flex flex-wrap items-center gap-1.5">
              <Badge variant="outline" className={cn("text-xs", statusCls)}>
                {task.status}
              </Badge>
              {category && (
                <Badge variant="secondary" className="text-xs uppercase">
                  {category}
                </Badge>
              )}
              {ctfdName && (
                <Badge variant="outline" className="text-xs">
                  CTFd
                </Badge>
              )}
              <span className="text-muted-foreground text-xs">
                {t("{n} findings", {
                  n: task.findings
                    ? task.findings.critical + task.findings.high + task.findings.medium + task.findings.low
                    : 0,
                })}
              </span>
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-1">
            {task.status === "running" && (
              <Button size="icon" variant="ghost" title={t("Pause")} disabled={busy} onClick={() => onControl("pause")}>
                <PauseIcon className="size-4" />
              </Button>
            )}
            {task.status === "paused" && (
              <Button size="icon" variant="ghost" title={t("Resume")} disabled={busy} onClick={() => onControl("resume")}>
                <PlayIcon className="size-4" />
              </Button>
            )}
            <Button size="icon" variant="ghost" asChild title={t("Open task detail")}>
              <Link href={`/function/tasks/detail?id=${encodeURIComponent(task.id)}`}>
                <ExternalLinkIcon className="size-4" />
              </Link>
            </Button>
          </div>
        </div>
      </CardHeader>
      <CardContent className="space-y-3">
        <p className="line-clamp-2 text-muted-foreground text-xs">{task.goal || task.description}</p>
        {flags.length > 0 && (
          <div className="space-y-1.5 rounded-md border border-emerald-500/30 bg-emerald-500/5 p-2.5">
            <div className="flex items-center gap-1.5 font-medium text-emerald-700 text-xs dark:text-emerald-400">
              <CheckCircle2Icon className="size-3.5" />
              {t("Detected Flags")}
            </div>
            <div className="flex flex-col gap-1.5">
              {flags.map((flag) => (
                <div key={flag} className="flex items-center gap-1.5">
                  <code className="min-w-0 flex-1 truncate rounded bg-background px-2 py-1 font-mono text-xs">
                    {flag}
                  </code>
                  <Button
                    size="icon"
                    variant="outline"
                    className="size-7 shrink-0"
                    title={t("Copy flag")}
                    onClick={() => {
                      void navigator.clipboard.writeText(flag);
                      toast.success(t("Flag copied"));
                    }}
                  >
                    <CopyIcon className="size-3.5" />
                  </Button>
                  {canSubmitCTFd && (
                    <Button
                      size="sm"
                      variant="default"
                      className="h-7 shrink-0 px-2 text-xs"
                      disabled={busy}
                      onClick={() => onSubmitFlag(flag)}
                    >
                      <SendIcon className="mr-1 size-3" />
                      {t("Submit")}
                    </Button>
                  )}
                </div>
              ))}
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  );
}

function QuickLaunchSheet({
  open,
  onOpenChange,
  onCreated,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCreated: () => void;
}) {
  const [name, setName] = React.useState("");
  const [category, setCategory] = React.useState<string>("web");
  const [target, setTarget] = React.useState("");
  const [flagFormat, setFlagFormat] = React.useState("flag{...}");
  const [description, setDescription] = React.useState("");
  const [files, setFiles] = React.useState<File[]>([]);
  const [seedFirstIntent, setSeedFirstIntent] = React.useState(true);
  const [turbo, setTurbo] = React.useState(true);
  const [graceSeconds, setGraceSeconds] = React.useState("120");
  const [branches, setBranches] = React.useState("0");

  const launchMut = useMutation({
    mutationFn: async () => {
      const trimmedName = name.trim();
      if (!trimmedName) throw new Error(t("Challenge name is required"));

      let workspaceDir: string | undefined;
      let uploadedFiles: { name: string; path: string; size: number }[] = [];
      if (files.length > 0) {
        const slug = sanitizeCTFSlug(trimmedName);
        workspaceDir = `ctf/${slug}`;
        await api.workspaceMkdir(workspaceDir);
        await api.workspaceUpload(workspaceDir, files);
        uploadedFiles = files.map((f) => ({
          name: f.name,
          path: `${workspaceDir}/${f.name}`,
          size: f.size,
        }));
      }

      const prompt = buildCTFPrompt({
        name: trimmedName,
        category,
        target,
        flagFormat,
        description,
        files: uploadedFiles,
        workspaceDir,
      });

      const grace = Math.max(0, Math.min(600, Number(graceSeconds) || 0));
      const branchCount = Number(branches) || 0;

      const task = await api.createTask({
        name: trimmedName,
        description: prompt.description,
        goal: prompt.goal,
        taskMode: "ctf",
        coverageEnabled: false,
        seedFirstIntent,
        turbo,
        bootstrapGraceSeconds: seedFirstIntent ? grace : 0,
        hypothesisBranches: branchCount > 0 ? branchCount : undefined,
      });

      saveCTFTaskMeta(task.id, {
        category,
        flagFormat: flagFormat.trim() || "flag{...}",
        target: target.trim() || undefined,
        workspaceDir,
      });
      return task;
    },
    onSuccess: (task) => {
      toast.success(t("CTF challenge launched: {name}", { name: task.name || task.id }));
      setName("");
      setTarget("");
      setDescription("");
      setFiles([]);
      onOpenChange(false);
      onCreated();
    },
    onError: (e) => toast.error(e.message),
  });

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className="w-full overflow-y-auto sm:max-w-lg">
        <SheetHeader>
          <SheetTitle>{t("New CTF Challenge")}</SheetTitle>
          <SheetDescription>
            {t("Launches a task in isolated CTF mode (no production throttling, direct goal execution).")}
          </SheetDescription>
        </SheetHeader>

        <div className="mt-4 grid gap-4 px-4 pb-6">
          <div className="grid gap-2">
            <Label htmlFor="ctf-name">{t("Challenge Name")}</Label>
            <Input
              id="ctf-name"
              placeholder="Baby Web / Echo Server"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="grid gap-2">
              <Label htmlFor="ctf-cat">{t("Category")}</Label>
              <Select value={category} onValueChange={setCategory}>
                <SelectTrigger id="ctf-cat">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {CTF_CATEGORIES.map((c) => (
                    <SelectItem key={c} value={c} className="uppercase">
                      {c}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="grid gap-2">
              <Label htmlFor="ctf-flag">{t("Flag Format")}</Label>
              <Input
                id="ctf-flag"
                className="font-mono"
                placeholder="flag{...}"
                value={flagFormat}
                onChange={(e) => setFlagFormat(e.target.value)}
              />
            </div>
          </div>

          <div className="grid gap-2">
            <Label htmlFor="ctf-target">{t("Target (URL or host:port)")}</Label>
            <Input
              id="ctf-target"
              className="font-mono"
              placeholder="http://10.0.0.5:8080 or nc 10.0.0.5 1337"
              value={target}
              onChange={(e) => setTarget(e.target.value)}
            />
          </div>

          <div className="grid gap-2">
            <Label htmlFor="ctf-desc">{t("Description & Hints")}</Label>
            <textarea
              id="ctf-desc"
              className="min-h-24 w-full rounded-md border bg-background px-3 py-2 text-sm"
              placeholder={t("Paste challenge description, source hints, or credentials…")}
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </div>

          <div className="grid gap-2">
            <Label htmlFor="ctf-files">{t("Challenge Files (optional)")}</Label>
            <div className="flex items-center gap-2">
              <Input
                id="ctf-files"
                type="file"
                multiple
                onChange={(e) => setFiles(Array.from(e.target.files ?? []))}
              />
            </div>
            {files.length > 0 && (
              <p className="text-muted-foreground text-xs">
                <UploadIcon className="mr-1 inline size-3" />
                {t("{n} file(s) selected — uploaded to /workspace/ctf/…", { n: files.length })}
              </p>
            )}
          </div>

          <div className="grid gap-3 rounded-lg border p-3">
            <div className="flex items-center justify-between gap-2">
              <div>
                <Label className="text-sm">{t("Seed First Intent")}</Label>
                <p className="text-muted-foreground text-xs">
                  {t("Start solving immediately without waiting for initial planning.")}
                </p>
              </div>
              <Switch checked={seedFirstIntent} onCheckedChange={setSeedFirstIntent} />
            </div>

            <div className="flex items-center justify-between gap-2">
              <div>
                <Label className="text-sm">{t("Turbo Mode")}</Label>
                <p className="text-muted-foreground text-xs">
                  {t("Auto-approve routine target actions for faster solving.")}
                </p>
              </div>
              <Switch checked={turbo} onCheckedChange={setTurbo} />
            </div>

            <div className="grid grid-cols-2 gap-3">
              <div className="grid gap-1.5">
                <Label htmlFor="ctf-grace" className="text-xs">
                  {t("Bootstrap Grace (s)")}
                </Label>
                <Input
                  id="ctf-grace"
                  type="number"
                  min={0}
                  max={600}
                  value={graceSeconds}
                  disabled={!seedFirstIntent}
                  onChange={(e) => setGraceSeconds(e.target.value)}
                />
              </div>
              <div className="grid gap-1.5">
                <Label htmlFor="ctf-branches" className="text-xs">
                  {t("Parallel Branches")}
                </Label>
                <Select value={branches} onValueChange={setBranches}>
                  <SelectTrigger id="ctf-branches">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="0">{t("Default (1)")}</SelectItem>
                    <SelectItem value="2">2</SelectItem>
                    <SelectItem value="3">3</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
          </div>

          <Button disabled={launchMut.isPending} onClick={() => launchMut.mutate()}>
            {launchMut.isPending ? <Loader2Icon className="animate-spin" /> : <FlagIcon />}
            {t("Launch CTF Solver")}
          </Button>
        </div>
      </SheetContent>
    </Sheet>
  );
}

function CTFdPanel({
  session,
  onSessionChange,
  onTaskCreated,
}: {
  session: CTFdSession | null;
  onSessionChange: (s: CTFdSession | null) => void;
  onTaskCreated: () => void;
}) {
  const [url, setUrl] = React.useState(session?.url ?? "");
  const [mode, setMode] = React.useState<"credentials" | "token">("credentials");
  const [username, setUsername] = React.useState("");
  const [password, setPassword] = React.useState("");
  const [token, setToken] = React.useState("");

  const [categoryFilter, setCategoryFilter] = React.useState("all");
  const [query, setQuery] = React.useState("");
  const [hideSolved, setHideSolved] = React.useState(false);
  const [selectedId, setSelectedId] = React.useState<number | null>(null);
  const [manualFlag, setManualFlag] = React.useState("");
  const [flagFormat, setFlagFormat] = React.useState("flag{...}");

  const loginMut = useMutation({
    mutationFn: () =>
      api.ctfdLogin({
        url: url.trim(),
        mode,
        username: username.trim(),
        password,
        token: token.trim(),
      }),
    onSuccess: (res) => {
      onSessionChange(res);
      setPassword("");
      setToken("");
      toast.success(t("Connected to CTFd as {user}", { user: res.username || res.url }));
    },
    onError: (e) => toast.error(e.message),
  });

  const logoutMut = useMutation({
    mutationFn: async () => {
      if (session) await api.ctfdLogout(session.session_id);
    },
    onSettled: () => {
      onSessionChange(null);
      setSelectedId(null);
    },
  });

  const challengesQuery = useQuery({
    queryKey: ["ctfd-challenges", session?.session_id],
    queryFn: () => api.ctfdChallenges(session!.session_id),
    enabled: Boolean(session?.session_id),
    retry: false,
  });

  const detailQuery = useQuery({
    queryKey: ["ctfd-challenge-detail", session?.session_id, selectedId],
    queryFn: () => api.ctfdChallengeDetail(session!.session_id, selectedId!),
    enabled: Boolean(session?.session_id && selectedId),
  });

  const submitMut = useMutation({
    mutationFn: async () => {
      if (!session || !selectedId) throw new Error(t("No challenge selected"));
      return api.ctfdSubmitFlag({
        session_id: session.session_id,
        challenge_id: selectedId,
        submission: manualFlag.trim(),
      });
    },
    onSuccess: (res) => {
      if (res.status === "correct" || res.status === "already_solved") {
        toast.success(res.message || t("Flag accepted ({status})", { status: res.status }));
        setManualFlag("");
        void challengesQuery.refetch();
      } else {
        toast.warning(res.message || t("CTFd response: {status}", { status: res.status }));
      }
    },
    onError: (e) => toast.error(e.message),
  });

  const solveMut = useMutation({
    mutationFn: async () => {
      const ch = detailQuery.data;
      if (!session || !ch) throw new Error(t("Challenge details not loaded"));
      let workspaceDir: string | undefined;
      let files: { name: string; path: string; size: number }[] = [];
      if (ch.files && ch.files.length > 0) {
        const dl = await api.ctfdDownloadFiles({
          session_id: session.session_id,
          challenge_id: ch.id,
          challenge_name: ch.name,
          files: ch.files,
        });
        workspaceDir = dl.dir;
        files = dl.files;
      }
      const prompt = buildCTFPrompt({
        name: ch.name,
        category: ch.category || "misc",
        target: ch.connection_info,
        flagFormat,
        description: ch.description,
        files,
        workspaceDir,
      });
      const task = await api.createTask({
        name: `[CTFd] ${ch.name}`,
        description: prompt.description,
        goal: prompt.goal,
        taskMode: "ctf",
        coverageEnabled: false,
        seedFirstIntent: true,
        turbo: true,
        bootstrapGraceSeconds: 120,
      });
      saveCTFTaskMeta(task.id, {
        category: (ch.category || "misc").toLowerCase(),
        flagFormat: flagFormat.trim() || "flag{...}",
        target: ch.connection_info,
        workspaceDir,
        ctfdChallengeId: ch.id,
        ctfdChallengeName: ch.name,
        ctfdUrl: session.url,
      });
      return task;
    },
    onSuccess: (task) => {
      toast.success(t("CTF challenge launched: {name}", { name: task.name || task.id }));
      setSelectedId(null);
      onTaskCreated();
    },
    onError: (e) => toast.error(e.message),
  });

  const challenges = challengesQuery.data ?? [];
  const categories = React.useMemo(() => {
    const set = new Set<string>();
    for (const c of challenges) {
      if (c.category) set.add(c.category);
    }
    return Array.from(set).sort();
  }, [challenges]);

  const filtered = React.useMemo(() => {
    const q = query.trim().toLowerCase();
    return challenges.filter((c) => {
      if (categoryFilter !== "all" && c.category !== categoryFilter) return false;
      if (hideSolved && c.solved_by_me) return false;
      if (q && !c.name.toLowerCase().includes(q) && !c.category.toLowerCase().includes(q)) return false;
      return true;
    });
  }, [challenges, categoryFilter, hideSolved, query]);

  if (!session) {
    return (
      <Card className="mx-auto max-w-lg">
        <CardHeader>
          <CardTitle>{t("Sign in to CTFd")}</CardTitle>
        </CardHeader>
        <CardContent className="grid gap-4">
          <p className="text-muted-foreground text-xs">
            {t("Connect directly to a CTFd instance to browse challenges, download attachments, and submit flags.")}
          </p>

          <div className="grid gap-2">
            <Label htmlFor="ctfd-url">{t("CTFd URL")}</Label>
            <Input
              id="ctfd-url"
              className="font-mono"
              placeholder="https://ctf.example.com"
              value={url}
              onChange={(e) => setUrl(e.target.value)}
            />
          </div>

          <div className="flex gap-2">
            <Button
              type="button"
              size="sm"
              variant={mode === "credentials" ? "default" : "outline"}
              onClick={() => setMode("credentials")}
            >
              {t("Username & Password")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant={mode === "token" ? "default" : "outline"}
              onClick={() => setMode("token")}
            >
              {t("API Token")}
            </Button>
          </div>

          {mode === "credentials" ? (
            <div className="grid gap-3">
              <div className="grid gap-2">
                <Label htmlFor="ctfd-user">{t("Username or Email")}</Label>
                <Input
                  id="ctfd-user"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                />
              </div>
              <div className="grid gap-2">
                <Label htmlFor="ctfd-pass">{t("Password")}</Label>
                <Input
                  id="ctfd-pass"
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>
            </div>
          ) : (
            <div className="grid gap-2">
              <Label htmlFor="ctfd-token">{t("CTFd Access Token")}</Label>
              <Input
                id="ctfd-token"
                type="password"
                className="font-mono"
                placeholder="ctfd_..."
                value={token}
                onChange={(e) => setToken(e.target.value)}
              />
            </div>
          )}

          <Button disabled={loginMut.isPending} onClick={() => loginMut.mutate()}>
            {loginMut.isPending ? <Loader2Icon className="animate-spin" /> : <LogInIcon />}
            {t("Connect & Fetch Challenges")}
          </Button>
        </CardContent>
      </Card>
    );
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border bg-card p-3">
        <div className="text-sm">
          <span className="font-medium">{session.url}</span>
          {session.username && (
            <span className="ml-2 text-muted-foreground">({session.username})</span>
          )}
        </div>
        <div className="flex items-center gap-2">
          <Button size="sm" variant="outline" onClick={() => void challengesQuery.refetch()} disabled={challengesQuery.isFetching}>
            <RefreshCwIcon className={cn("size-3.5", challengesQuery.isFetching && "animate-spin")} />
            {t("Refresh")}
          </Button>
          <Button size="sm" variant="ghost" onClick={() => logoutMut.mutate()}>
            <LogOutIcon className="size-3.5" />
            {t("Disconnect")}
          </Button>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-3">
        <div className="relative min-w-56 flex-1">
          <SearchIcon className="absolute top-2.5 left-2.5 size-4 text-muted-foreground" />
          <Input
            className="pl-8"
            placeholder={t("Search challenges…")}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </div>
        <label className="flex items-center gap-2 text-sm">
          <Switch checked={hideSolved} onCheckedChange={setHideSolved} />
          {t("Hide solved")}
        </label>
      </div>

      <div className="flex flex-wrap gap-1.5">
        <Button
          size="sm"
          variant={categoryFilter === "all" ? "default" : "outline"}
          onClick={() => setCategoryFilter("all")}
        >
          {t("All")} ({challenges.length})
        </Button>
        {categories.map((cat) => (
          <Button
            key={cat}
            size="sm"
            variant={categoryFilter === cat ? "default" : "outline"}
            onClick={() => setCategoryFilter(cat)}
          >
            {cat}
          </Button>
        ))}
      </div>

      {challengesQuery.isError ? (
        <Card>
          <CardContent className="flex items-center justify-between gap-3 py-6">
            <p className="text-destructive text-sm">{(challengesQuery.error as Error).message}</p>
            <Button size="sm" variant="outline" onClick={() => onSessionChange(null)}>
              {t("Sign in again")}
            </Button>
          </CardContent>
        </Card>
      ) : challengesQuery.isLoading ? (
        <div className="flex items-center justify-center py-12 text-muted-foreground text-sm">
          <Loader2Icon className="mr-2 size-4 animate-spin" />
          {t("Fetching challenges from CTFd…")}
        </div>
      ) : (
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {filtered.map((ch: CTFdChallengeSummary) => (
            <Card
              key={ch.id}
              className="cursor-pointer transition-colors hover:border-primary/50"
              onClick={() => {
                setSelectedId(ch.id);
                setManualFlag("");
              }}
            >
              <CardHeader className="pb-2">
                <div className="flex items-start justify-between gap-2">
                  <CardTitle className="text-base">{ch.name}</CardTitle>
                  {ch.solved_by_me && (
                    <Badge variant="outline" className="border-emerald-500/40 bg-emerald-500/10 text-emerald-600 text-xs">
                      {t("Solved")}
                    </Badge>
                  )}
                </div>
              </CardHeader>
              <CardContent className="flex items-center justify-between text-muted-foreground text-xs">
                <Badge variant="secondary">{ch.category}</Badge>
                <span className="font-mono font-medium text-foreground">{ch.value} pts</span>
              </CardContent>
            </Card>
          ))}
        </div>
      )}

      <Sheet open={selectedId !== null} onOpenChange={(o) => !o && setSelectedId(null)}>
        <SheetContent className="w-full overflow-y-auto sm:max-w-lg">
          <SheetHeader>
            <SheetTitle>{detailQuery.data?.name || t("Challenge Details")}</SheetTitle>
            <SheetDescription>
              {detailQuery.data ? `${detailQuery.data.category} · ${detailQuery.data.value} pts` : ""}
            </SheetDescription>
          </SheetHeader>

          {detailQuery.isLoading ? (
            <div className="flex items-center justify-center py-12 text-muted-foreground text-sm">
              <Loader2Icon className="mr-2 size-4 animate-spin" />
              {t("Loading challenge…")}
            </div>
          ) : detailQuery.data ? (
            <div className="mt-4 grid gap-4 px-4 pb-6">
              {detailQuery.data.connection_info && (
                <div className="grid gap-1">
                  <Label className="text-xs">{t("Connection Info")}</Label>
                  <code className="rounded-md border bg-muted px-3 py-2 font-mono text-xs break-all">
                    {detailQuery.data.connection_info}
                  </code>
                </div>
              )}

              {detailQuery.data.description && (
                <div className="grid gap-1">
                  <Label className="text-xs">{t("Description")}</Label>
                  <div className="whitespace-pre-wrap rounded-md border bg-muted/40 p-3 text-sm">
                    {detailQuery.data.description}
                  </div>
                </div>
              )}

              {detailQuery.data.files && detailQuery.data.files.length > 0 && (
                <div className="grid gap-1.5">
                  <Label className="text-xs">
                    {t("Attachments ({n})", { n: detailQuery.data.files.length })}
                  </Label>
                  <div className="space-y-1">
                    {detailQuery.data.files.map((f) => (
                      <div key={f} className="flex items-center gap-2 rounded border px-2.5 py-1.5 font-mono text-xs">
                        <FileArchiveIcon className="size-3.5 shrink-0 text-muted-foreground" />
                        <span className="truncate">{f.split("?")[0].split("/").pop() || f}</span>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              <div className="grid gap-2">
                <Label htmlFor="ctfd-flag-fmt" className="text-xs">
                  {t("Expected Flag Format")}
                </Label>
                <Input
                  id="ctfd-flag-fmt"
                  className="font-mono"
                  value={flagFormat}
                  onChange={(e) => setFlagFormat(e.target.value)}
                />
              </div>

              <Button disabled={solveMut.isPending} onClick={() => solveMut.mutate()}>
                {solveMut.isPending ? <Loader2Icon className="animate-spin" /> : <FlagIcon />}
                {t("Solve with ARTEX")}
              </Button>

              <div className="grid gap-2 border-t pt-4">
                <Label htmlFor="ctfd-submit-flag">{t("Submit Flag to CTFd")}</Label>
                <div className="flex gap-2">
                  <Input
                    id="ctfd-submit-flag"
                    className="font-mono"
                    placeholder="flag{...}"
                    value={manualFlag}
                    onChange={(e) => setManualFlag(e.target.value)}
                  />
                  <Button
                    variant="outline"
                    disabled={!manualFlag.trim() || submitMut.isPending}
                    onClick={() => submitMut.mutate()}
                  >
                    {submitMut.isPending ? <Loader2Icon className="animate-spin" /> : <SendIcon />}
                    {t("Submit")}
                  </Button>
                </div>
              </div>
            </div>
          ) : null}
        </SheetContent>
      </Sheet>
    </div>
  );
}
