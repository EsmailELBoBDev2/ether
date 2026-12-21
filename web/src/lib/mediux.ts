import { apiFetch, ApiError } from "./api";

/**
 * Owner API for MediUX artwork sets (#1760). Shapes follow the agreed
 * MediUX console/backend contract; the backend owns matching and storage.
 */

export type MediuxSetType = "movie" | "show" | "collection" | "boxset";

export type MediuxAssetKind =
  "poster" | "backdrop" | "season_poster" | "title_card" | "logo" | "collection_poster";

export type MediuxSetCard = {
  setId: string;
  setType: MediuxSetType;
  title: string;
  creator: { username: string; avatarUrl?: string };
  languages?: string[];
  textless?: boolean;
  popularity?: number;
  dateUpdated?: string;
  counts: Partial<
    Record<
      "poster" | "backdrop" | "seasonPosters" | "titleCards" | "logo" | "collectionPosters",
      number
    >
  >;
  thumbs?: { kind: MediuxAssetKind; label: string; imageUrl: string }[];
  application?: { id: string; autoSync: boolean; skipTitleOverlays: boolean };
};

export type MediuxImageSource = "automatic" | "tmdb" | "manual" | "mediux" | "upload";

export type MediuxAsset = {
  id: string;
  setId: string;
  kind: MediuxAssetKind;
  targetKey?: string;
  targetLabel: string;
  seasonNumber?: number;
  episodeNumber?: number;
  imageUrl: string;
  fullUrl?: string;
  titled?: boolean;
  allowed: boolean;
  reason?: string;
  current?: { imageUrl: string; source: MediuxImageSource };
  applied?: boolean;
};

export type MediuxPreview = {
  previewId: string;
  set: MediuxSetCard;
  sets?: MediuxSetCard[];
  assets: MediuxAsset[];
  syncAvailable: boolean;
};

export type MediuxAssetStatus = "applied" | "edited_after" | "reverted";

export type MediuxApplication = {
  id: string;
  setId: string;
  setType: MediuxSetType;
  creator: { username: string; avatarUrl?: string };
  title: string;
  appliedAt: string;
  dateUpdated?: string;
  autoSync: boolean;
  skipTitleOverlays: boolean;
  syncAvailable: boolean;
  assets: {
    assetId: string;
    kind: MediuxAssetKind;
    targetKey: string;
    targetLabel: string;
    imageUrl: string;
    status: MediuxAssetStatus;
  }[];
};

export type MediuxConflict = { assetId: string; reason: string };

export type MediuxSetsQuery = {
  targetKey: string;
  q?: string;
  creator?: string;
  language?: string;
  sort?: "popular" | "updated";
  cursor?: string;
};

const BASE = "/artwork/mediux";
const json = (body: unknown): RequestInit => ({
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify(body),
});

export const mediuxApi = {
  sets: (query: MediuxSetsQuery, signal?: AbortSignal) => {
    const params = new URLSearchParams();
    for (const [k, v] of Object.entries(query)) if (v) params.set(k, String(v));
    return apiFetch<{ sets: MediuxSetCard[] | null; nextCursor?: string | null }>(
      `${BASE}/sets?${params}`,
      { signal },
    );
  },
  preview: (
    body: { targetKey?: string; input: string; setType?: MediuxSetType },
    signal?: AbortSignal,
  ) => apiFetch<MediuxPreview>(`${BASE}/preview`, { ...json(body), signal }),
  apply: (body: {
    previewId: string;
    assetIds: string[];
    autoSync: boolean;
    skipTitleOverlays: boolean;
  }) =>
    apiFetch<{ application: MediuxApplication; conflicts?: MediuxConflict[] | null }>(
      `${BASE}/apply`,
      json(body),
    ),
  applications: (targetKey: string, signal?: AbortSignal) =>
    apiFetch<MediuxApplication[] | null>(
      `${BASE}/applications?targetKey=${encodeURIComponent(targetKey)}`,
      { signal },
    ),
  update: (id: string, body: { autoSync?: boolean; skipTitleOverlays?: boolean }) =>
    apiFetch<{ application: MediuxApplication }>(`${BASE}/applications/${encodeURIComponent(id)}`, {
      ...json(body),
      method: "PATCH",
    }),
  sync: (id: string) =>
    apiFetch<{
      application: MediuxApplication;
      changed: number;
      conflicts?: MediuxConflict[] | null;
    }>(`${BASE}/applications/${encodeURIComponent(id)}/sync`, json({})),
  revert: (id: string, assetIds?: string[]) =>
    apiFetch<{
      application: MediuxApplication;
      restored: number;
      conflicts?: MediuxConflict[] | null;
    }>(`${BASE}/applications/${encodeURIComponent(id)}/revert`, json({ assetIds: assetIds ?? [] })),
};

/** Set types offered when a pasted bare ID matches more than one kind of set. */
export function ambiguousSetTypes(err: unknown): MediuxSetType[] | null {
  if (!(err instanceof ApiError) || err.code !== "ambiguous_input") return null;
  const details = (err.body as { error?: { details?: { setTypes?: unknown } } } | null)?.error
    ?.details;
  const types = Array.isArray(details?.setTypes) ? details.setTypes : [];
  const known = types.filter((v): v is MediuxSetType =>
    ["movie", "show", "collection", "boxset"].includes(String(v)),
  );
  return known.length ? known : null;
}

/** Asset groups shown as checkboxes, in the order of the owner mockup. */
export const MEDIUX_GROUPS: readonly MediuxAssetKind[] = [
  "poster",
  "backdrop",
  "season_poster",
  "title_card",
  "logo",
  "collection_poster",
];

/**
 * Splits the single filter box into the API's filters: `textless`/`xx` is the
 * textless language, a two-letter code is a language, `@name` is a creator and
 * anything else is free text.
 */
export function parseSetFilter(input: string): Pick<MediuxSetsQuery, "q" | "creator" | "language"> {
  const out: Pick<MediuxSetsQuery, "q" | "creator" | "language"> = {};
  const words: string[] = [];
  for (const raw of input.trim().split(/\s+/)) {
    if (!raw) continue;
    const word = raw.toLowerCase();
    if (word === "textless" || word === "xx") out.language = "xx";
    else if (raw.startsWith("@") && raw.length > 1) out.creator = raw.slice(1);
    else if (!out.language && isLanguageCode(word)) out.language = word;
    else words.push(raw);
  }
  if (words.length) out.q = words.join(" ");
  return out;
}

function isLanguageCode(word: string): boolean {
  if (!/^[a-z]{2}$/.test(word)) return false;
  try {
    return new Intl.DisplayNames(["en"], { type: "language" }).of(word) !== word;
  } catch {
    return false;
  }
}
