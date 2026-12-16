import text_cs from "../i18n/cs.json";
import text_da from "../i18n/da.json";
import text_de from "../i18n/de.json";
import text_en from "../i18n/en.json";
import text_es from "../i18n/es.json";
import text_fi from "../i18n/fi.json";
import text_fr from "../i18n/fr.json";
import text_it from "../i18n/it.json";
import text_ja from "../i18n/ja.json";
import text_ko from "../i18n/ko.json";
import text_nb from "../i18n/nb.json";
import text_nl from "../i18n/nl.json";
import text_pl from "../i18n/pl.json";
import text_pt_BR from "../i18n/pt-BR.json";
import text_ru from "../i18n/ru.json";
import text_sv from "../i18n/sv.json";
import text_tr from "../i18n/tr.json";
import text_uk from "../i18n/uk.json";
import text_zh_CN from "../i18n/zh-CN.json";
import text_zh_TW from "../i18n/zh-TW.json";
import {
  auth,
  ListingError,
  listDirectory,
  mediaURL,
  segments,
  shareAddress,
} from "./webdav";
import type { ListedEntry, ListingHost } from "./webdav";

type Kind = "remote-movies" | "remote-shows";
interface SourceFile {
  path: string;
  size: number;
  modified: number;
}
interface Match {
  RelPath: string;
  Kind: string;
  Title: string;
  Year: number;
  Season: number;
  Episodes: number[] | null;
  Coordinates: { Season: number; Episode: number }[] | null;
  Parts: string[] | null;
  NeedsLook: boolean;
  Candidates:
    | { IDs: { TMDB: number; IMDB: string; TVDB: number }; Title: string }[]
    | null;
}
interface Item {
  id: string;
  title: string;
  level: string;
  parentId?: string;
  index?: number;
  year?: number;
  fields?: Record<string, string>;
  hints?: {
    address: string;
    files: SourceFile[];
    parts?: { name?: string; size: number; mime: string }[];
  };
}
interface Request {
  path: string;
  method: string;
  locale?: string;
  query?: Record<string, string>;
  body?: { item?: Item; partIndex?: number };
}
interface Host extends ListingHost {
  settings: { get(): Record<string, unknown> };
  media: {
    identifyListing(
      arrFolder: string,
      entries: SourceFile[],
      selected: string[],
    ): Match[];
  };
  kv: {
    get(key: string): string | null;
    put(key: string, value: string): void;
    delete(key: string): void;
  };
  kinds: {
    upsert(kind: Kind, items: Item[]): { accepted: number };
    delete(kind: Kind, ids: string[]): void;
  };
}
declare const ether: Host;

const messages: Record<string, typeof text_en> = {
  cs: text_cs,
  da: text_da,
  de: text_de,
  en: text_en,
  es: text_es,
  fi: text_fi,
  fr: text_fr,
  it: text_it,
  ja: text_ja,
  ko: text_ko,
  nb: text_nb,
  nl: text_nl,
  pl: text_pl,
  "pt-BR": text_pt_BR,
  ru: text_ru,
  sv: text_sv,
  tr: text_tr,
  uk: text_uk,
  "zh-CN": text_zh_CN,
  "zh-TW": text_zh_TW,
};

const KINDS: Kind[] = ["remote-movies", "remote-shows"];
const JOB = "/ether/job/refresh-folders";
const STATE_KEY = "folder-refresh";
const PAGE_SIZE = 60;
const MAX_FOLDERS = 5000;

interface Folder {
  root: string;
  path: string;
}
interface ItemKeys {
  "remote-movies": string[];
  "remote-shows": string[];
}
interface Snapshot {
  listing: string;
  keys: ItemKeys;
}
interface Work {
  signature: string;
  pending: Folder[];
  seen: string[];
  previous: string[];
  page?: {
    listing: string;
    files: SourceFile[];
    offset: number;
    keys: ItemKeys;
  };
  started: boolean;
}

function read<T>(key: string): T | undefined {
  const raw = ether.kv.get(key);
  return raw === null ? undefined : (JSON.parse(raw) as T);
}

function write(key: string, value: unknown) {
  ether.kv.put(key, JSON.stringify(value));
}

function stableID(...parts: (string | number)[]): string {
  const text = JSON.stringify(parts);
  let forward = 14695981039346656037n;
  let reverse = forward;
  for (let i = 0; i < text.length; i++) {
    forward = BigInt.asUintN(
      64,
      (forward ^ BigInt(text.charCodeAt(i))) * 1099511628211n,
    );
    reverse = BigInt.asUintN(
      64,
      (reverse ^ BigInt(text.charCodeAt(text.length - i - 1))) * 1099511628211n,
    );
  }
  return (
    forward.toString(16).padStart(16, "0") +
    reverse.toString(16).padStart(16, "0")
  );
}

function settings() {
  const data = ether.settings.get();
  const raw = String(data.webdavAddress ?? "");
  const connections = Number(data.webdavConnections ?? 2);
  const paths = [
    ...new Set(
      [
        ...(Array.isArray(data.webdavFolderPicks)
          ? data.webdavFolderPicks.map(String)
          : []),
        ...String(data.webdavFolders ?? "").split(/\r?\n/),
      ]
        .map((entry) => entry.trim())
        .filter(Boolean)
        .map((entry) => segments(entry).join("/")),
    ),
  ];
  const roots = paths.filter(
    (folder) =>
      !paths.some(
        (other) =>
          other !== folder && (!other || folder.startsWith(other + "/")),
      ),
  );
  if (roots.length > 32) throw new ListingError("folders");
  return {
    enabled: data["integration.webdav.enabled"] === true,
    address: raw ? shareAddress(raw) : "",
    connections: Math.max(
      2,
      Math.min(4, Number.isInteger(connections) ? connections : 2),
    ),
    roots,
    arrFolder: String(data.webdavArrFolder ?? "").trim(),
  };
}

function folderKey(address: string, folder: Folder): string {
  return "directory:" + stableID(address, folder.root, folder.path);
}

function keys(): ItemKeys {
  return { "remote-movies": [], "remote-shows": [] };
}

function parentFolder(path: string): string {
  const slash = path.lastIndexOf("/");
  return slash < 0 ? "" : path.slice(0, slash);
}

function matchedItems(
  address: string,
  folder: Folder,
  files: SourceFile[],
  matches: Match[],
): Record<Kind, Item[]> {
  const movie = new Map<string, Item>();
  const television = new Map<string, Item>();
  const byName = new Map(
    files.map((file) => [file.path.normalize("NFC"), file]),
  );
  for (const match of matches) {
    if (match.Kind !== "movie" && match.Kind !== "episode") continue;
    const selected = (match.Parts?.length ? match.Parts : [match.RelPath]).map(
      (part) => byName.get(part),
    );
    if (selected.some((file) => !file)) continue;
    const sourceFiles = selected.map((file) => ({
      ...file!,
      path: folder.root ? `${folder.root}/${file!.path}` : file!.path,
    }));
    const identity = match.NeedsLook ? undefined : match.Candidates?.[0];
    const title =
      identity?.Title || match.Title || match.RelPath.split("/").pop()!;
    const id = stableID(address, folder.root, sourceFiles[0].path);
    const fields: Record<string, string> = { catalogue: "webdav" };
    if (identity?.IDs.TMDB) fields.tmdb = String(identity.IDs.TMDB);
    if (identity?.IDs.IMDB) fields.imdb = identity.IDs.IMDB;
    if (identity?.IDs.TVDB) fields.tvdb = String(identity.IDs.TVDB);
    const parts =
      sourceFiles.length > 1
        ? sourceFiles.map((file) => ({
            name: file.path.split("/").pop(),
            size: file.size,
            mime: mime(file.path),
          }))
        : undefined;
    const hints = { address, files: sourceFiles, parts };
    if (match.Kind === "movie") {
      movie.set(id, {
        id,
        title,
        level: "movie",
        year: match.Year || undefined,
        fields,
        hints,
      });
      continue;
    }
    const coordinates = match.Coordinates?.length
      ? match.Coordinates.map(({ Season, Episode }) => ({
          season: Season,
          episode: Episode,
        }))
      : match.Season < 0
        ? []
        : (match.Episodes ?? []).map((episode) => ({
            season: match.Season,
            episode,
          }));
    if (!coordinates.length) continue;
    const parent = parentFolder(match.RelPath);
    const showFolder = /(?:^|\/)(?:season[ ._-]*\d+|specials)$/i.test(parent)
      ? parentFolder(parent)
      : parent;
    const show = stableID(
      address,
      folder.root,
      identity?.IDs.TMDB ||
        identity?.IDs.TVDB ||
        identity?.IDs.IMDB ||
        showFolder + "/" + title,
    );
    television.set(show, {
      id: show,
      title,
      level: "show",
      year: match.Year || undefined,
    });
    for (const { season, episode } of coordinates) {
      const seasonID = stableID(show, season);
      television.set(seasonID, {
        id: seasonID,
        title: String(season),
        index: season,
        level: "season",
        parentId: show,
      });
      const episodeID = stableID(id, season, episode);
      television.set(episodeID, {
        id: episodeID,
        title: `S${season}E${episode}`,
        level: "episode",
        parentId: seasonID,
        index: episode,
        fields,
        hints,
      });
    }
  }
  return {
    "remote-movies": [...movie.values()],
    "remote-shows": [...television.values()],
  };
}

function signatureOf(entries: ListedEntry[]): string {
  return stableID(JSON.stringify(entries));
}

function folderFiles(folder: Folder, entries: ListedEntry[]): SourceFile[] {
  return entries
    .filter((entry) => !entry.directory && entry.size > 0)
    .map(({ path, size, modified }) => ({
      path: folder.root ? path.slice(folder.root.length + 1) : path,
      size,
      modified,
    }));
}

function publish(
  address: string,
  arrFolder: string,
  folder: Folder,
  page: NonNullable<Work["page"]>,
  key: string,
) {
  // Keep all pages of one directory in the listing context for stack and
  // episode naming. Only the selected page performs metadata searches.
  const files = page.files.slice(page.offset, page.offset + PAGE_SIZE);
  const mapped =
    arrFolder && folder.root
      ? `${arrFolder.replace(/[/\\]+$/, "")}/${folder.root}`
      : arrFolder;
  const matches = ether.media.identifyListing(
    mapped,
    page.files,
    files.map((file) => file.path),
  );
  const results = matchedItems(address, folder, page.files, matches);
  const old = read<Snapshot>(key) ?? { listing: "", keys: keys() };

  for (const kind of KINDS) {
    const items = results[kind];
    const leafIDs = items.filter((item) => item.hints).map((item) => item.id);
    page.keys[kind] = [...new Set([...page.keys[kind], ...leafIDs])];
    old.keys[kind] = [...new Set([...old.keys[kind], ...leafIDs])];
  }
  // Journal every possible ID before publishing it. A later pass can remove
  // items written before an interrupted update.
  old.listing = "";
  write(key, old);
  for (const kind of KINDS) {
    const items = results[kind];
    for (let index = 0; index < items.length; index += PAGE_SIZE) {
      const batch = items.slice(index, index + PAGE_SIZE);
      if (ether.kinds.upsert(kind, batch).accepted !== batch.length)
        throw new ListingError("unavailable");
    }
  }
  page.offset += files.length;
  if (page.offset < page.files.length) return false;
  removeKeys(old.keys, page.keys);
  write(key, { listing: page.listing, keys: page.keys } satisfies Snapshot);
  return true;
}

function removeKeys(old: ItemKeys, keep = keys()) {
  for (const kind of KINDS) {
    const retained = new Set(keep[kind]);
    const stale = old[kind].filter((id) => !retained.has(id));
    for (let offset = 0; offset < stale.length; offset += PAGE_SIZE) {
      ether.kinds.delete(kind, stale.slice(offset, offset + PAGE_SIZE));
    }
  }
}

function refresh(config: ReturnType<typeof settings>) {
  if (!config.enabled || !config.address) return { done: true };
  const signature = stableID(config.address, config.arrFolder, ...config.roots);
  const stored = read<Work>(STATE_KEY);
  let work = stored;
  if (!work || work.signature !== signature || !work.started) {
    work = {
      signature,
      pending: config.roots.map((root) => ({ root, path: root })),
      seen: [],
      previous: [
        ...new Set([...(stored?.previous ?? []), ...(stored?.seen ?? [])]),
      ],
      started: true,
    };
    write(STATE_KEY, work);
  }
  if (!work.pending.length) {
    const seen = new Set(work.seen);
    const stale = work.previous.filter((key) => !seen.has(key));
    for (const key of stale.slice(0, PAGE_SIZE)) {
      const snapshot = read<Snapshot>(key);
      if (snapshot) removeKeys(snapshot.keys);
      ether.kv.delete(key);
    }
    work.previous = stale.slice(PAGE_SIZE);
    work.started = work.previous.length !== 0;
    write(STATE_KEY, work);
    if (work.started) return { continueInMs: 250 };
    write("integration.webdav.status", {
      health: "ok",
      lastSync: new Date().toISOString(),
    });
    return { done: true };
  }
  const folder = work.pending[0];
  const key = folderKey(config.address, folder);
  if (!work.page) {
    const entries = listDirectory(ether, config.address, folder.path);
    const children = entries
      .filter((entry) => entry.directory)
      .map((entry) => ({ root: folder.root, path: entry.path }));
    if (work.seen.length + work.pending.length + children.length > MAX_FOLDERS)
      throw new ListingError("large");
    work.pending.push(...children);
    const listing = stableID(config.arrFolder, signatureOf(entries));
    if (read<Snapshot>(key)?.listing === listing) {
      work.pending.shift();
      work.seen.push(key);
      write(STATE_KEY, work);
      return { continueInMs: 250 };
    }
    work.page = {
      listing,
      files: folderFiles(folder, entries),
      offset: 0,
      keys: keys(),
    };
    // Include partially published folders in the next reconciliation after
    // settings changes, even if this pass never reaches its final page.
    if (!work.previous.includes(key)) work.previous.push(key);
    write(STATE_KEY, work);
  }
  if (publish(config.address, config.arrFolder, folder, work.page, key)) {
    work.pending.shift();
    work.seen.push(key);
    delete work.page;
  }
  write(STATE_KEY, work);
  return { continueInMs: 250 };
}

function mime(path: string): string {
  switch (path.split(".").pop()?.toLowerCase()) {
    case "mp4":
    case "m4v":
      return "video/mp4";
    case "webm":
      return "video/webm";
    case "mov":
      return "video/quicktime";
    case "ts":
    case "m2ts":
    case "mts":
      return "video/mp2t";
    case "mkv":
      return "video/x-matroska";
    default:
      return "application/octet-stream";
  }
}

function resolve(req: Request, config: ReturnType<typeof settings>) {
  const hints = req.body?.item?.hints;
  const file = hints?.files[req.body?.partIndex ?? 0];
  if (
    !config.enabled ||
    !file ||
    hints?.address !== config.address ||
    !config.roots.some((root) => !root || file.path.startsWith(root + "/"))
  )
    return { sources: [] };
  return {
    sources: [
      {
        id: stableID(file.path, file.size, file.modified),
        pattern: "range",
        name: file.path.split("/").pop(),
        mime: mime(file.path),
        url: mediaURL(config.address, file.path),
        size: file.size,
        connections: config.connections,
        httpBasicAuth: auth,
      },
    ],
  };
}

function folderOptions(address: string, query: string) {
  if (!address || query.length > 4096) return [];
  const slash = query.lastIndexOf("/");
  const folder = segments(slash < 0 ? "" : query.slice(0, slash)).join("/");
  const prefix = query.slice(slash + 1).toLowerCase();
  const entries = listDirectory(ether, address, folder, 1200);
  const options = entries
    .filter(
      (entry) =>
        entry.directory &&
        (entry.path.split("/").pop() ?? "").toLowerCase().startsWith(prefix),
    )
    .slice(0, 40)
    .map(({ path }) => ({ value: path, label: "/" + path }));
  if (!folder && query === "/") options.unshift({ value: "/", label: "/" });
  return options;
}

export function handle(req: Request) {
  try {
    const config = settings();
    if (
      req.path === "/ether/options/webdavFolderPicks" &&
      req.method === "GET"
    ) {
      return {
        status: 200,
        body: folderOptions(config.address, (req.query?.q ?? "/").trim()),
      };
    }
    if (req.path === "/ether/v1/setup/check-folders" && req.method === "POST") {
      if (!config.roots.length) throw new ListingError("folders");
      return { status: 200, body: { ok: true } };
    }
    if (req.path === JOB && req.method === "POST")
      return { status: 200, body: refresh(config) };
    if (
      (req.path === "/ether/v1/setup/check-webdav" ||
        req.path === "/ether/test") &&
      req.method === "POST"
    ) {
      if (!config.address) throw new ListingError("address");
      for (const root of (config.roots.length ? config.roots : [""]).slice(
        0,
        1,
      ))
        listDirectory(ether, config.address, root);
      return { status: 200, body: { ok: true } };
    }
    if (
      /^\/ether\/v1\/kinds\/remote-(movies|shows)\/resolve$/.test(req.path) &&
      req.method === "POST"
    ) {
      return { status: 200, body: resolve(req, config) };
    }
    return { status: 404, body: {} };
  } catch (err) {
    const reason = err instanceof ListingError ? err.reason : "unavailable";
    if (req.path.startsWith("/ether/options/"))
      return { status: 200, body: [] };
    const locale = req.locale ?? "";
    const copy =
      messages[locale] ?? messages[locale.split("-")[0]] ?? messages.en;
    if (req.path.startsWith("/ether/v1/setup/") || req.path === "/ether/test") {
      return {
        status: 200,
        body: { ok: false, detail: copy[reason], message: copy[reason] },
      };
    }
    const code =
      reason === "signin"
        ? "auth"
        : reason === "unavailable"
          ? "upstream_unavailable"
          : "invalid_settings";
    return {
      status: reason === "unavailable" ? 503 : 422,
      body: { error: { code, message: copy[reason] } },
    };
  }
}
