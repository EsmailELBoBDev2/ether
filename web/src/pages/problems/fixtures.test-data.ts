/**
 * Temporary Problems fixtures for console tests (and local screenshots) until
 * the backend's mock handlers (web/src/mock/problems.ts) land. Shapes follow
 * the owner API contract under /ether/api/problems.
 */
import type { Problem, ProblemSummary } from "../../lib/problems";

const ago = (minutes: number, now = Date.now()) => new Date(now - minutes * 60_000).toISOString();

export function problemFixtures(now = Date.now()): Problem[] {
  return [
    {
      id: "prb_play_livingroom",
      type: "playback.session.failed",
      severity: "critical",
      status: "open",
      headline: "Living Room TV couldn't start 3 titles",
      subject: { kind: "device", id: "dev_livingroom", name: "Living Room TV" },
      affected: { viewers: 2, devices: 1, plays: 3 },
      occurrences: 3,
      firstSeen: ago(95, now),
      lastSeen: ago(12, now),
      summary:
        "Three titles never started on Living Room TV. Each time, the release Ether picked could not be read in time, and the backup release failed too.",
      alreadyDone: [
        "Tried a backup release for each title.",
        "Recorded more detail for this device, so the next failure explains itself.",
      ],
      fixes: [
        { label: "Check the Usenet providers", href: "/sources/usenet", kind: "link" },
        { label: "See the failed Plays", href: "/activity/history", kind: "link" },
      ],
      affectedDetail: {
        viewers: [
          { id: "1", name: "Sam" },
          { id: "2", name: "Riley" },
        ],
        devices: [{ id: "dev_livingroom", name: "Living Room TV" }],
        titles: [
          { key: "movie:603", title: "The Matrix" },
          { key: "movie:27205", title: "Inception" },
          { key: "show:1396:s01e01", title: "Breaking Bad · S1 E1" },
        ],
      },
      timeline: [
        {
          at: ago(95, now),
          kind: "occurrence",
          text: "The Matrix didn't start for Sam.",
          detail: { Release: "1080p WEB-DL", Reason: "Download stalled" },
          logs: [
            {
              at: ago(95.2, now),
              level: "warn",
              msg: "segment fetch slow",
              attrs: { session: "s-41", wait: "8.1s" },
            },
            {
              at: ago(95, now),
              level: "error",
              msg: "playback start timed out",
              attrs: { session: "s-41" },
            },
          ],
        },
        {
          at: ago(94.8, now),
          kind: "action",
          text: "Ether switched to a backup release.",
        },
        {
          at: ago(40, now),
          kind: "occurrence",
          text: "Inception didn't start for Riley.",
          logs: [
            {
              at: ago(40, now),
              level: "error",
              msg: "playback start timed out",
              attrs: { session: "s-52" },
            },
          ],
        },
        {
          at: ago(39.5, now),
          kind: "event",
          text: "A Usenet provider reported it was busy.",
        },
        {
          at: ago(12, now),
          kind: "occurrence",
          text: "Breaking Bad · S1 E1 didn't start for Sam.",
        },
      ],
    },
    {
      id: "prb_indexer_budget",
      type: "indexer.budget.exhausted",
      severity: "warning",
      status: "open",
      headline: "My Indexer ran out of searches for today",
      subject: { kind: "indexer", id: "idx_1", name: "My Indexer" },
      affected: { viewers: 0, devices: 0, plays: 0 },
      occurrences: 1,
      firstSeen: ago(180, now),
      lastSeen: ago(180, now),
      summary:
        "My Indexer allows a set number of searches each day and Ether has used them all. Searches use your other indexers until it resets at midnight.",
      alreadyDone: ["Paused searches on My Indexer until it resets."],
      fixes: [{ label: "Open indexer limits", href: "/sources/indexers", kind: "link" }],
      affectedDetail: { viewers: [], devices: [], titles: [] },
      timeline: [
        {
          at: ago(180, now),
          kind: "occurrence",
          text: "My Indexer said the daily limit is used up.",
        },
      ],
    },
    {
      id: "prb_backup",
      type: "backup.failed",
      severity: "warning",
      status: "resolved",
      headline: "Last night's backup didn't finish",
      subject: { kind: "server", id: "backup", name: "Backups" },
      affected: { viewers: 0, devices: 0, plays: 0 },
      occurrences: 1,
      firstSeen: ago(60 * 26, now),
      lastSeen: ago(60 * 26, now),
      resolvedAt: ago(60 * 2, now),
      summary: "The backup folder was full. The next backup finished normally.",
      alreadyDone: [],
      fixes: [{ label: "Open backups", href: "/maintenance/backups", kind: "link" }],
      affectedDetail: { viewers: [], devices: [], titles: [] },
      timeline: [
        { at: ago(60 * 26, now), kind: "occurrence", text: "The backup stopped: no space left." },
        { at: ago(60 * 2, now), kind: "recovery", text: "The next backup finished." },
      ],
    },
  ];
}

export function summaryOf(p: Problem): ProblemSummary {
  const {
    summary: _summary,
    alreadyDone: _done,
    fixes: _fixes,
    affectedDetail: _detail,
    timeline: _timeline,
    ...rest
  } = p;
  return rest;
}

/**
 * A fetch wrapper answering /ether/api/problems* from fixtures and handing
 * everything else to `next`. Records POSTs so tests can check actions.
 */
export function problemsFetch(
  next: (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>,
  problems: Problem[] = problemFixtures(),
) {
  const posts: string[] = [];
  const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    });
  const handler = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const raw = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const url = new URL(raw, "http://ether.test");
    const m = /^\/ether\/api\/problems(?:\/([^/]+))?(?:\/([^/]+))?$/.exec(url.pathname);
    if (!m) return next(input, init);
    const [, id, action] = m;
    const method = (init?.method ?? "GET").toUpperCase();
    const open = problems.filter((p) => p.status === "open");
    if (!id) {
      const status = url.searchParams.get("status") ?? "open";
      const q = (url.searchParams.get("q") ?? "").toLowerCase();
      const items = problems
        .filter((p) => (status === "open" ? p.status === "open" : p.status !== "open"))
        .filter((p) => !q || `${p.headline} ${p.subject.name}`.toLowerCase().includes(q))
        .map(summaryOf);
      return json({
        items,
        counts: { open: open.length, resolved: problems.length - open.length },
      });
    }
    if (id === "summary") {
      return json({
        open: open.length,
        critical: open.filter((p) => p.severity === "critical").length,
      });
    }
    const problem = problems.find((p) => p.id === decodeURIComponent(id));
    if (!problem) return json({ error: "not found" }, 404);
    if (method === "POST") {
      posts.push(`${action}:${problem.id}`);
      if (action === "resolve") problem.status = "resolved";
      if (action === "reopen") problem.status = "open";
      if (action === "mute") problem.status = "muted";
      if (action === "explain") return json({ text: "Plain explanation." });
      return json({ ok: true });
    }
    if (action === "bundle")
      return new Response("bundle", { headers: { "Content-Type": "text/plain" } });
    return json(problem);
  };
  return { handler, posts, problems };
}
