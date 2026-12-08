import {
  plugin,
  PluginHttpError,
  type Manifest,
  type PluginContext,
  type FolderPage,
  type CatalogTitleSummary,
  type EtherHost,
  type LocalNFOMatch,
} from "../../typescript/src/index.ts";
import manifest from "./manifest.json" with { type: "json" };
import en from "./i18n/en.json" with { type: "json" };
import fr from "./i18n/fr.json" with { type: "json" };

type Match = { tmdbId: number; type: string };
type Item = { root: string; path: string; season?: number; episode?: number; manual?: boolean };
type Unmatched = { root: string; name: string };
type SidecarCoverage = { nfo: [string, LocalNFOMatch][]; partial?: boolean };
const manualPrefix = (type: string, id: number | string) => `manual:${type}:${id}:`;
const headOf = (path: string) => path.split("/", 1)[0];
const matchKey = (root: string, name: string) =>
  "match:" + JSON.stringify([root, name]);
const matchedKey = (root: string, name: string) =>
  "matched-file-head:" + JSON.stringify([root, name]);
const rootedPath = (root: string, path: string) =>
  root.endsWith("/") ? root + path : root + "/" + path;
const read = <T>(v: unknown): T => v as T;
const parse = (value: string | null, fallback: any) => {
  try {
    return value ? JSON.parse(value) : fallback;
  } catch {
    return fallback;
  }
};
const video = /\.(mkv|mp4|m4v|avi|mov|ts|webm)$/i;
// Provider ID tags as Radarr, Sonarr, Jellyfin and Plex write them in folder
// names: "{tmdb-603}", "[tmdbid-603]", "{tvdb-81189}", "[imdbid-tt0133093]".
const idTag = /[[{](tmdb|tvdb|imdb)(?:id)?-((?:tt)?\d+)[\]}]/gi;
function identity(name: string) {
  const ids = Array.from(name.matchAll(idTag), (m) => ({
    provider: m[1].toLowerCase(),
    id: m[2].toLowerCase(),
  }));
  const clean = name
    .replace(/\.(mkv|mp4|m4v|avi|mov|ts|webm)$/i, "")
    .replace(/[._]/g, " ")
    .trim();
  const year = clean.match(/\((\d{4})\)/);
  return {
    title: (year ? clean.slice(0, year.index) : clean).trim(),
    year: year ? Number(year[1]) : undefined,
    ids,
  };
}
// Folder names cannot hold every character of a catalogue title ("Mr. Robot"
// becomes "Mr  Robot" above, "Re:ZERO" is often saved as "Re ZERO"), so titles
// compare by letters and digits only.
const normTitle = (s: string) =>
  s
    .normalize("NFKD")
    .replace(/\p{M}/gu, "")
    .toLocaleLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, " ")
    .trim();
const kindMatches = (type: string, isSeries: boolean) =>
  isSeries ? ["show", "series"].includes(type) : type === "movie";
// A tagged folder is matched by ID. The tag only counts when the catalogue
// title it names is of the right kind (a TMDB number can be a movie and a show).
function byTag(
  ctx: PluginContext,
  ids: { provider: string; id: string }[],
  isSeries: boolean,
): Match | undefined {
  for (const { provider, id } of ids) {
    let t: CatalogTitleSummary | null = null;
    try {
      t = read<CatalogTitleSummary | null>(
        ctx.ether.catalog.get(`${provider}:${id}`),
      );
    } catch {
      continue;
    }
    if (t?.tmdbId && kindMatches(t.type, isSeries))
      return { tmdbId: t.tmdbId, type: isSeries ? "series" : "movie" };
  }
  return undefined;
}
const folderOf = (path: string) =>
  path.slice(0, Math.max(0, path.lastIndexOf("/")));
const sidecarPath = (dir: string, name: string) =>
  dir ? dir + "/" + name : name;
const sidecarName = (name: string) =>
  /^(movie|tvshow)\.nfo$/i.test(name)
    ? name.toLowerCase()
    : name.replace(/\.nfo$/i, ".nfo");

function sidecarMatcher(
  ctx: PluginContext,
  root: string,
  sidecars: Map<string, string>,
) {
  const resolved = new Map<string, LocalNFOMatch | null>();
  const find = (
    path: string,
    kind: "movie" | "show" | "episode" | "file",
    showId?: number,
  ) => {
    const actual = sidecars.get(path);
    if (!actual) return null;
    const key = JSON.stringify([actual, kind, showId]);
    if (!resolved.has(key)) {
      let match: LocalNFOMatch | null = null;
      try {
        match = read<LocalNFOMatch | null>(
          ctx.ether.folders.matchNFO?.(root, actual, kind, showId) ?? null,
        );
      } catch {
        // Missing or unreadable sidecars leave filename matching available.
      }
      resolved.set(key, match);
    }
    return resolved.get(key) ?? null;
  };
  return (path: string, item: Item): LocalNFOMatch | null => {
    const dir = folderOf(path);
    let showPath = sidecarPath(dir, "tvshow.nfo");
    for (let parent = dir; !sidecars.has(showPath) && parent;) {
      parent = folderOf(parent);
      showPath = sidecarPath(parent, "tvshow.nfo");
    }
    const show = find(showPath, "show");
    const stem = path.replace(video, ".nfo");
    const movie = sidecarPath(dir, "movie.nfo");
    if (show || item.episode !== undefined) {
      return (
        find(stem, "episode", show?.tmdbId) ??
        (item.episode === undefined ? null : show)
      );
    }
    if (stem === movie || !sidecars.has(stem)) return find(movie, "movie");
    return find(stem, "file");
  };
}

const scanPath = (root: string, path: string) =>
  /^(?:[a-z]:|\\)/i.test(root) ? path.replaceAll("\\", "/") : path;

function folderVideos(
  ctx: PluginContext,
  root: string,
  path = "",
  top = "",
  sidecars?: Map<string, string>,
) {
  const grouped: Record<string, Item[]> = Object.create(null);
  const pending: { path: string; top: string; depth: number; cursor?: string }[] = [
    { path, top, depth: top ? 1 : 0 },
  ];
  while (pending.length) {
    const cur = pending.shift()!;
    const { entries, nextCursor } = read<FolderPage>(
      ctx.ether.folders.list(root, cur.path, { cursor: cur.cursor }),
    );
    if (nextCursor) pending.unshift({ ...cur, cursor: nextCursor });
    for (const e of entries) {
      if (e.dir && cur.depth < 10)
        pending.push({
          path: e.path,
          top: cur.top || e.name,
          depth: cur.depth + 1,
        });
      else if (sidecars && !e.dir && /\.nfo$/i.test(e.name)) {
        const path = scanPath(root, e.path);
        sidecars.set(sidecarPath(folderOf(path), sidecarName(e.name)), e.path);
      } else if (!e.dir && video.test(e.name)) {
        read(ctx.ether.folders.stat(root, e.path));
        const top = cur.top || e.name;
        (grouped[top] ||= []).push(videoItem(root, e.path));
      }
    }
  }
  return grouped;
}

function videoItem(root: string, path: string): Item {
  const ep = path.match(/s(\d{1,2})e(\d{1,3})/i);
  return {
    root,
    path,
    ...(ep ? { season: Number(ep[1]), episode: Number(ep[2]) } : {}),
  };
}

function manualMatch(ctx: PluginContext, root: string, top: string): Match | null {
  return parse(read<string | null>(ctx.ether.kv.get(matchKey(root, top))), null);
}

function scanRoot(
  ctx: PluginContext,
  root: string,
  byId: Record<string, Item[]>,
  unmatched: Unmatched[],
  matched: Map<string, string>,
  background: boolean,
) {
  const sidecars = new Map<string, string>();
  const grouped = folderVideos(ctx, root, "", "", background ? sidecars : undefined);
  const matchSidecar = sidecarMatcher(ctx, root, sidecars);
  for (const [top, items] of Object.entries(grouped)) {
    const headKey = matchedKey(root, top);
    let manual = manualMatch(ctx, root, top);
    const saved =
      !background && !manual
        ? (parse(
            read<string | null>(ctx.ether.kv.get(headKey)),
            null,
          ) as SidecarCoverage | null)
        : null;
    const previousNFO = new Map(saved?.nfo);
    const pending: Item[] = [];
    const nfo = new Map<string, LocalNFOMatch>();
    if (!manual) {
      for (const item of items) {
        const match = background
          ? matchSidecar(scanPath(root, item.path), item)
          : previousNFO.get(item.path);
        if (match) nfo.set(item.path, match);
        else pending.push(item);
      }
      // The owner can save a match while the background lookups are running.
      if (background && nfo.size) manual = manualMatch(ctx, root, top);
    }
    const add = (match: Match, item: Item) => {
      (byId[`index:${match.type}:${match.tmdbId}`] ||= []).push(item);
    };
    if (manual) {
      for (const item of items) add(manual, { ...item, manual: true });
      matched.set(headKey, "1");
      continue;
    }
    for (const item of items) {
      const match = nfo.get(item.path);
      if (!match) continue;
      add(
        {
          tmdbId: match.tmdbId,
          type: match.type === "movie" ? "movie" : "series",
        },
        {
          ...item,
          season: match.season ?? item.season,
          episode: match.episode ?? item.episode,
        },
      );
    }
    const saveCoverage = (partial = false) => {
      if (nfo.size)
        matched.set(headKey, JSON.stringify({ nfo: [...nfo], partial }));
      else if (!partial) matched.set(headKey, "1");
    };
    if (!pending.length) {
      saveCoverage();
      continue;
    }
    const isSeries = grouped[top].some((i) => i.episode !== undefined);
    const guess = identity(top);
    const tagged = byTag(ctx, guess.ids, isSeries);
    const found = tagged
      ? []
      : read<{ titles: CatalogTitleSummary[] }>(
          ctx.ether.catalog.search(guess.title, 20, 0),
        ).titles || [];
    const wanted = normTitle(guess.title);
    const candidates = found
      .filter(
        (t) =>
          t.tmdbId &&
          kindMatches(t.type, isSeries) &&
          normTitle(t.title) === wanted &&
          (!guess.year || t.year === guess.year),
      )
      .map((t) => ({ tmdbId: t.tmdbId!, type: isSeries ? "series" : "movie" }));
    const match =
      tagged || (candidates.length === 1 ? candidates[0] : undefined);
    if (!match) {
      unmatched.push({ root, name: top });
      saveCoverage(true);
      continue;
    }
    saveCoverage();
    for (const item of pending) add(match, item);
  }
}

// An unconfigured install has no folder grants. Older conformance hosts did
// not implement folders.roots at all, so treat that the same as an empty grant
// set: a scheduled scan is still successful and simply clears stale state.
function folderRoots(ctx: PluginContext): string[] {
  try {
    return read<string[]>(ctx.ether.folders.roots()) || [];
  } catch {
    return [];
  }
}

function scan(
  ctx: PluginContext,
  roots = folderRoots(ctx),
  background = false,
) {
  const byId: Record<string, Item[]> = {};
  const unmatched: Unmatched[] = [];
  const matched = new Map<string, string>();
  for (const root of roots)
    scanRoot(ctx, root, byId, unmatched, matched, background);
  const previous = new Set(
    read<string[]>(ctx.ether.kv.list("matched-file-head:")),
  );
  for (const [key, value] of matched) {
    if (!previous.delete(key) || ctx.ether.kv.get(key) !== value)
      ctx.ether.kv.put(key, value);
  }
  for (const key of previous) ctx.ether.kv.delete(key);

  const old = read<string[]>(ctx.ether.kv.list("index:"));
  for (const key of Object.keys(byId))
    ctx.ether.kv.put(key, JSON.stringify(byId[key]));
  for (const key of old) if (!byId[key]) ctx.ether.kv.delete(key);
  ctx.ether.kv.put("unmatched", JSON.stringify(unmatched));
  ctx.ether.kv.put("scanned", JSON.stringify(roots));
  return roots.length;
}
function videosAt(ctx: PluginContext, root: string, name: string): Item[] {
  const entry = read<{ dir: boolean }>(ctx.ether.folders.stat(root, name));
  if (entry.dir) return folderVideos(ctx, root, name, name)[name] ?? [];
  return video.test(name) ? [videoItem(root, name)] : [];
}

function indexedVideos(ctx: PluginContext, type: string, id: string): Item[] {
  const indexed: Item[] = parse(
    read<string | null>(ctx.ether.kv.get(`index:${type}:${id}`)),
    [],
  );
  const prefix = manualPrefix(type, id);
  const pointers = read<string[]>(ctx.ether.kv.list(prefix)) || [];
  const manualPointers = new Set(pointers);
  const pendingManual = new Set(manualPointers);
  const folders = new Map<string, Match | null>();
  const matches = (match: Match) => match.type === type && String(match.tmdbId) === id;
  const items = indexed.filter(({ root, path, manual }) => {
    const name = headOf(scanPath(root, path));
    const key = matchKey(root, name);
    if (!folders.has(key)) folders.set(key, manualMatch(ctx, root, name));
    const match = folders.get(key);
    if (!match) return true;
    if (!matches(match)) return false;
    // A partial automatic index for the same title can predate the manual match.
    // Use the pointer until a scan indexes the whole folder under that match.
    const pointer = prefix + JSON.stringify([root, name]);
    if (manual) pendingManual.delete(pointer);
    return manual || !manualPointers.has(pointer);
  });
  for (const pointer of pendingManual) {
    const [root, name] = parse(pointer.slice(prefix.length), []);
    if (!root || !name) continue;
    const match = manualMatch(ctx, root, name);
    if (!match || !matches(match)) continue;
    try {
      read(ctx.ether.folders.stat(root, name));
      const saved = parse(read<string | null>(ctx.ether.kv.get(pointer)), null);
      if (Array.isArray(saved)) items.push(...saved);
    } catch {
      // The folder may have moved or become unavailable since it was matched.
    }
  }
  return items;
}

export function createPlugin(host?: EtherHost) {
  return plugin({
    manifest: manifest as Manifest,
    host,
    strings: { en, fr },
    routes: {
      job(_req, ctx) {
        scan(ctx, folderRoots(ctx), true);
        return { ok: true };
      },
      fileCoverage({ root, paths }, ctx) {
        const matched = new Map<string, boolean | Set<string>>();
        const covered = paths.filter((path) => {
          const head = headOf(path);
          let found = matched.get(head);
          if (found === undefined) {
            if (manualMatch(ctx, root, head)) {
              found = true;
            } else {
              const value = read<string | null>(ctx.ether.kv.get(matchedKey(root, head)));
              const coverage = parse(value, null) as SidecarCoverage | null;
              found = coverage?.partial
                ? new Set(coverage.nfo.map(([file]) => scanPath(root, file)))
                : value !== null;
            }
            matched.set(head, found);
          }
          return typeof found === "boolean" ? found : found.has(path);
        });
        return { covered };
      },
      stream(req, ctx) {
        const parts = req.id.match(/^tmdb:(\d+)(?::(\d+):(\d+))?$/);
        if (!parts) return { streams: [] };
        const items = indexedVideos(ctx, req.type, parts[1]);
        return {
          streams: items
            .filter(
              (i) =>
                req.type !== "series" ||
                (i.season === Number(parts[2]) &&
                  i.episode === Number(parts[3])),
            )
            .map((i) => ({
              name: ctx.t("release"),
              title: i.path.split(/[\\/]/).pop(),
              ether: {
                file: rootedPath(i.root, i.path),
                releaseName: i.path.split(/[\\/]/).pop(),
              },
            })),
        };
      },
      // Category searches (manifest contributes.source.search): a kind
      // plugin looking for a film or episode by text gets the same folder
      // files as candidates. Ether checks each path is still inside a
      // granted folder before it becomes a candidate and again when it is
      // opened, so there is nothing to list or open here (no releaseFiles
      // or openStream routes). A folder that is briefly unmounted simply
      // drops out and the caller's other sources take over.
      sourceSearch(req, ctx) {
        const wanted = normTitle(req.query);
        if (!wanted) return { streams: [] };
        const movies = req.categories.includes(2000);
        const series = req.categories.includes(5000);
        const found = read<{ titles: CatalogTitleSummary[] }>(
          ctx.ether.catalog.search(req.query, 20, 0),
        ).titles || [];
        const streams: any[] = [];
        for (const t of found) {
          if (!t.tmdbId || normTitle(t.title) !== wanted) continue;
          if (!["movie", "show", "series"].includes(t.type)) continue;
          const type = t.type === "movie" ? "movie" : "series";
          if ((type === "movie" && !movies) || (type === "series" && !series))
            continue;
          const items = indexedVideos(ctx, type, String(t.tmdbId));
          for (const i of items) {
            let size: number | undefined;
            try {
              size = read<{ size?: number }>(
                ctx.ether.folders.stat(i.root, i.path),
              ).size;
            } catch {
              // Ether reads a hosted file's size itself when size is omitted.
            }
            streams.push({
              name: ctx.t("release"),
              ether: {
                file: rootedPath(i.root, i.path),
                releaseName: i.path.split(/[\\/]/).pop(),
                ...(size ? { size } : {}),
              },
            });
          }
        }
        return { streams };
      },
      view(req, ctx) {
        const scanned = read<string | null>(ctx.ether.kv.get("scanned"));
        const saved = new Set(read<string[]>(ctx.ether.kv.list("match:")));
        const unmatched = (parse(
          read<string | null>(ctx.ether.kv.get("unmatched")),
          [],
        ) as Unmatched[]).filter(({ root, name }) => !saved.has(matchKey(root, name)));
        // A path appears twice (heading and match parameters). Allow six
        // JSON bytes per code unit for escaping and leave room for controls.
        const longestPath = unmatched.reduce(
          (length, { root, name }) => Math.max(length, root.length + name.length + 1),
          0,
        );
        const maxFolderBytes = 512 + 12 * longestPath;
        const pageSize = Math.max(1, Math.min(18, Math.floor((512 * 1024) / maxFolderBytes)));
        const lastPage = Math.max(1, Math.ceil(unmatched.length / pageSize));
        const requested = Number(req.query.page);
        const page = Number.isSafeInteger(requested)
          ? Math.min(lastPage, Math.max(1, requested))
          : 1;
        const start = (page - 1) * pageSize;
        const folders = unmatched.slice(start, start + pageSize);
        const pageButton = (page: number, label: string) => ({
          kind: "widget",
          widget: "ether.actionButton",
          props: { action: "page", label, params: { page }, variant: "outline" },
        });
        const controls: any[] = [];
        if (unmatched.length > 0) {
          controls.push({
            kind: "text",
            content: ctx.t("showing", {
              first: start + 1,
              last: start + folders.length,
              total: unmatched.length,
            }),
          });
          if (page > 1) controls.push(pageButton(page - 1, "$t:previousPage"));
          if (page < lastPage) controls.push(pageButton(page + 1, "$t:nextPage"));
        }
        const body: any[] = [
          {
            kind: "widget",
            widget: "ether.actionButton",
            props: { action: "scan", label: "$t:scan" },
          },
          ...controls,
          ...folders.map(({ root, name }, i) => ({
            kind: "panel",
            title: { $: `folder${i}` },
            blocks: [
              {
                kind: "widget",
                widget: "ether.titleMatch",
                props: {
                  action: "match",
                  label: "$t:search",
                  params: { root, folder: name },
                },
              },
            ],
          })),
        ];
        if (!unmatched.length)
          body.push({
            kind: "text",
            content: !scanned
              ? "$t:notScanned"
              : scanned === "[]"
                ? "$t:noFolder"
                : "$t:empty",
          });
        return {
          spec: {
            specVersion: 1,
            layout: "list",
            header: [
              {
                kind: "page-header",
                title: "$t:page",
                description: "$t:description",
              },
            ],
            body,
          },
          data: Object.fromEntries(
            folders.map(({ root, name }, i) => [
              `folder${i}`,
              rootedPath(root, name),
            ]),
          ),
        };
      },
      action(req, ctx) {
        if (req.action === "scan") {
          if (!scan(ctx)) throw new Error(ctx.t("noFolder"));
          return { toast: ctx.t("scanned"), refresh: true };
        }
        type Input = {
          root?: string;
          folder?: string;
          tmdbId?: number;
          mediaType?: string;
          page?: number;
        };
        const request = req.input as Input & { params?: Input };
        const input = request.params ?? request;
        if (req.action === "page") {
          return { open: { page: "matches", params: { page: String(input.page ?? 1) } } };
        }
        const { root, folder, tmdbId, mediaType } = input;
        if (req.action !== "match" || !root || !folder || !folderRoots(ctx).includes(root))
          throw new PluginHttpError(400, "invalid_settings", ctx.t("folderUnavailable"));
        if (typeof tmdbId !== "number" || !Number.isSafeInteger(tmdbId) || tmdbId <= 0 ||
            !["movie", "show", "series"].includes(mediaType ?? ""))
          throw new PluginHttpError(400, "invalid_settings", ctx.t("titleUnavailable"));

        const type = mediaType === "movie" ? "movie" : "series";
        const current = manualMatch(ctx, root, folder);
        if (current?.tmdbId === tmdbId && current.type === type)
          return { toast: ctx.t("saved"), refresh: true };

        const unmatched: Unmatched[] = parse(
          read<string | null>(ctx.ether.kv.get("unmatched")), [],
        );
        if (current || !unmatched.some(({ root: r, name }) => r === root && name === folder))
          throw new PluginHttpError(409, "invalid_settings", ctx.t("folderChanged"));
        let videos: Item[];
        try {
          videos = videosAt(ctx, root, folder);
          if (!videos.length) throw new Error();
        } catch {
          throw new PluginHttpError(409, "invalid_settings", ctx.t("folderUnavailable"));
        }

        // Publish the title lookup first. A pointer is only used once the
        // authoritative folder match is committed. Scans never write either key.
        ctx.ether.kv.put(
          manualPrefix(type, tmdbId) + JSON.stringify([root, folder]),
          JSON.stringify(videos),
        );
        ctx.ether.kv.put(matchKey(root, folder), JSON.stringify({ tmdbId, type }));
        return { toast: ctx.t("saved"), refresh: true };
      },
    },
  });
}
export const handle = createPlugin().handle;
