import {
  STUDIO_PRESETS,
  normalizeOverlays,
  type OverlayCacheStats,
  type Overlays,
} from "../pages/metadata/model";

import type { PosterProviderConfig } from "../lib/types";
import type { PosterSourceRegistry } from "../pages/metadata/PosterProviders";
import type { RatingSourceRegistry } from "../pages/metadata/RatingBadgeSources";

const mockRatings = [
  { id: "tmdb", label: "TMDB", mark: "TMDB", value: 8.6, scale: 10 },
  { id: "imdb", label: "IMDb", mark: "IMDb", value: 8.8, scale: 10 },
  { id: "tomatoes", label: "Rotten Tomatoes critics", mark: "RT", value: 93, scale: 100 },
  { id: "popcorn", label: "Rotten Tomatoes audience", mark: "RT Audience", value: 91, scale: 100 },
  { id: "metacritic", label: "Metacritic", mark: "MC", value: 89, scale: 100 },
  { id: "trakt", label: "Trakt", mark: "Trakt", value: 86, scale: 100 },
  { id: "letterboxd", label: "Letterboxd", mark: "LB", value: 4.2, scale: 5 },
  { id: "plugin:film-society:score", label: "Film Society", mark: "FS", value: 8.4, scale: 10 },
];

/** Offline editing fixtures. Production previews always use the Go renderer. */
export function createMetadataMock(posters: () => PosterProviderConfig | undefined) {
  let overlays = normalizeOverlays({
    enabled: true,
    quality: true,
    ratings: true,
    size: "small",
    ratingSources: ["tomatoes", "imdb", "plugin:film-society:score"],
  });
  let cache: OverlayCacheStats = {
    memoryHits: 142,
    diskHits: 38,
    renders: 12,
    coalesced: 3,
    memoryEvictions: 0,
    diskEvictions: 0,
    diskErrors: 0,
    memoryBytes: 2_400_000,
    diskBytes: 18_600_000,
    memoryLimitBytes: 16 * 1024 * 1024,
    diskLimitBytes: 256 * 1024 * 1024,
    memoryEntries: 6,
    diskEntries: 24,
    inFlight: 0,
  };
  let ratings = {
    enabled: true,
    provider: "mdblist",
    apiKey: "[configured]",
    backupProvider: "omdb",
    backupApiKey: "[configured]",
    critic: "tomatoes",
    audience: "popcorn",
    missing: "tmdb",
    cacheHours: 168,
  };
  const artwork = new Map<string, unknown>();
  return (
    method: string,
    path: string,
    body: unknown,
    query: URLSearchParams,
  ): Response | undefined => {
    const json = (v: unknown, status = 200) =>
      new Response(JSON.stringify(v), {
        status,
        headers: { "Content-Type": "application/json" },
      });
    const ratingSources = () =>
      mockRatings.filter(
        ({ id }) =>
          id === "tmdb" ||
          id.startsWith("plugin:") ||
          (ratings.enabled &&
            [
              ratings.apiKey && ratings.provider,
              ratings.backupApiKey && ratings.backupProvider,
            ].some(
              (provider) =>
                provider === "mdblist" ||
                (provider === "omdb" && ["imdb", "tomatoes", "metacritic"].includes(id)),
            )),
      );
    const defaultOrder = ratings.enabled
      ? [...new Set([ratings.critic, ratings.audience])]
      : ["tmdb"];
    if (path === "/discovery/overlays/rating-sources") {
      return json({ sources: ratingSources(), defaultOrder } satisfies RatingSourceRegistry);
    }
    if (path === "/discovery/overlays/poster-sources") {
      const cfg = posters();
      const source = (id: string, label: string, configured: boolean, search = label) => ({
        id,
        label,
        configured,
        setup: `/services/overview?search=${encodeURIComponent(search)}`,
      });
      return json({
        order: cfg?.order ?? ["owner", "rpdb", "tmdb"],
        sources: [
          source("tmdb", "TMDB", true),
          source("tvdb", "TheTVDB", false),
          source(
            "owner",
            "Your posters",
            cfg?.ownerEnabled !== false && !!cfg?.assetFolder,
            "PosterFlow",
          ),
          source("postersplus", "PostersPlus", !!cfg?.accounts?.postersplus?.enabled),
          source("xrdb", "XRDB", !!cfg?.accounts?.xrdb?.enabled),
          source("betterposters", "BetterPosters", !!cfg?.accounts?.betterposters?.enabled),
          source("rpdb", "RPDB", !!cfg?.accounts?.rpdb?.enabled),
          source("custom", "Custom posters", !!cfg?.accounts?.custom?.enabled),
          source("plugin:film-society", "Film Society", true),
        ],
      } satisfies PosterSourceRegistry);
    }
    if (path === "/discovery/overlays/settings") {
      if (method === "PUT") overlays = normalizeOverlays(body as Overlays);
      return json(overlays);
    }
    if (path === "/discovery/overlays/presets") {
      return json(STUDIO_PRESETS);
    }
    if (path === "/discovery/overlays/cache") {
      if (method === "DELETE") {
        cache = {
          ...cache,
          memoryBytes: 0,
          diskBytes: 0,
          memoryEntries: 0,
          diskEntries: 0,
        };
      }
      return json(cache);
    }
    if (path === "/discovery/ratings/settings") {
      if (method === "PUT") {
        const next = { ...ratings, ...(body as Partial<typeof ratings>) };
        const key = String(next.apiKey ?? "").trim();
        const resolvedKey = key === "[configured]" ? ratings.apiKey : key;
        if (next.enabled && !resolvedKey) {
          return json(
            { error: { code: "validation", message: "an owner API key is required" } },
            400,
          );
        }
        const backupKey = String(next.backupApiKey ?? "").trim();
        const resolvedBackup = backupKey === "[configured]" ? ratings.backupApiKey : backupKey;
        if (next.backupProvider && !resolvedBackup) {
          return json(
            { error: { code: "validation", message: "backup provider requires an API key" } },
            400,
          );
        }
        ratings = {
          ...next,
          apiKey: resolvedKey ? "[configured]" : "",
          backupApiKey: next.backupProvider && resolvedBackup ? "[configured]" : "",
        };
      }
      return json(ratings);
    }
    if (path.startsWith("/discovery/ratings/refresh/"))
      return json([{ source: "imdb", value: 8.6, scale: 10 }]);
    if (path.startsWith("/discovery/overlays/artwork/")) {
      if (method === "PUT") artwork.set(path, body);
      return json(artwork.get(path) ?? { posters: [], backdrops: [] });
    }
    if (path.startsWith("/discovery/overlays/variants/"))
      return json({ posters: [], backdrops: [] });
    if (path.startsWith("/discovery/overlays/explain/")) {
      const s = normalizeOverlays(JSON.parse(query.get("settings") || "{}"));
      const ratingLabel =
        s.ratingStyle === "combined" ? "8.6" : s.hideDenominator ? "TMDB 8.6" : "TMDB 8.6/10";
      const facts = {
        status: ["NEW SEASON"],
        quality: [],
        ratings: [ratingLabel],
        details: ["2025 · 120m"],
      };
      const layers = (Object.keys(facts) as (keyof typeof facts)[]).map((key) => ({
        key,
        state: !s.enabled || !s[key] ? "off" : facts[key].length ? "ready" : "unavailable",
        labels: s.enabled && s[key] ? facts[key] : [],
        reason:
          key === "quality"
            ? "No verified playback yet; release-name guesses are excluded"
            : key === "ratings" && s.ratingStyle === "combined"
              ? "Combined 8.6 from TMDB 8.6/10"
              : "Catalogue fixture data",
      }));
      return json({ labels: layers.flatMap((l) => l.labels), layers });
    }
    if (path === "/discovery/overlays/sample" || path.startsWith("/discovery/overlays/preview/")) {
      const s = normalizeOverlays(JSON.parse(query.get("settings") || "{}"));
      const sample = path === "/discovery/overlays/sample";
      const landscape = query.get("aspect") === "landscape";
      const available = ratingSources();
      const selected = (s.ratingSources ?? defaultOrder).flatMap((id) =>
        available.filter((source) => source.id === id),
      );
      const ratingLabels =
        s.ratingStyle === "combined" && selected.length
          ? [
              (
                selected.reduce((sum, score) => sum + (score.value / score.scale) * 10, 0) /
                selected.length
              ).toFixed(1),
            ]
          : selected.map(({ mark, value, scale }) =>
              scale === 100
                ? `${mark} ${value}%`
                : `${mark} ${value}${s.hideDenominator ? "" : `/${scale}`}`,
            );
      const labels = s.enabled
        ? [
            s.status && "NEW SEASON",
            s.quality && sample && "4K · HDR",
            ...(s.ratings ? ratingLabels : []),
            s.details && (sample ? "2025 · 48m · TV-14" : "2025 · 120m"),
          ].filter(Boolean)
        : [];
      const color = /^#[0-9a-f]{6}$/i.test(s.accent) ? s.accent : "#d4a574";
      if (landscape) {
        const badgeText = labels.join("  ·  ");
        return new Response(
          `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360" viewBox="0 0 640 360"><defs><radialGradient id="sky" cx="65%" cy="25%"><stop stop-color="#79604e"/><stop offset="1" stop-color="#0e1e2b"/></radialGradient></defs><path fill="url(#sky)" d="M0 0h640v360H0z"/><circle cx="430" cy="105" r="46" fill="#efc38f"/><path d="M0 220Q130 165 260 235T640 205V360H0" fill="#142f39"/><path d="M0 275Q190 235 380 285T640 250V360H0" fill="#0b1f2b"/><text x="28" y="290" fill="#f4eada" font-family="sans-serif" font-weight="bold" font-size="30">AFTER THE TIDE</text>${badgeText ? `<rect x="28" y="308" width="584" height="32" rx="8" fill="#14202a" fill-opacity="0.82"/><circle cx="44" cy="324" r="3" fill="${color}"/><text x="56" y="329" fill="#f6f5f1" font-size="13" font-family="sans-serif">${badgeText}</text>` : ""}</svg>`,
          { headers: { "Content-Type": "image/svg+xml" } },
        );
      }
      const fontSize = s.size === "small" ? 15 : s.size === "large" ? 22 : 18;
      const y = s.position === "top" ? 28 : 678 - (Math.ceil(labels.length / 2) - 1) * 47;
      const badges = labels
        .map(
          (label, i) =>
            `<g transform="translate(${22 + (i % 2) * 232},${y + Math.floor(i / 2) * 47})"><rect width="224" height="39" rx="9" fill="#14202a" fill-opacity="${s.style === "solid" ? 1 : 0.8}"/><circle cx="14" cy="20" r="3" fill="${color}"/><text x="25" y="26" fill="#f6f5f1" font-size="${fontSize}" font-family="sans-serif">${label}</text></g>`,
        )
        .join("");
      return new Response(
        `<svg xmlns="http://www.w3.org/2000/svg" width="500" height="750" viewBox="0 0 500 750"><defs><radialGradient id="sky" cx="60%" cy="30%"><stop stop-color="#79604e"/><stop offset="1" stop-color="#0e1e2b"/></radialGradient></defs><path fill="url(#sky)" d="M0 0h500v750H0z"/><circle cx="290" cy="200" r="70" fill="#efc38f"/><path d="M0 390Q80 290 160 420T500 350V750H0" fill="#142f39"/><path d="M0 530Q120 450 250 535T500 470V750H0" fill="#0b1f2b"/><g fill="#f4eada" text-anchor="middle" font-family="sans-serif" font-weight="bold"><text x="250" y="460" font-size="45">AFTER</text><text x="250" y="512" font-size="45">THE TIDE</text><text x="250" y="545" font-size="11">ETHER ORIGINAL ART · SAMPLE FACTS</text></g>${badges}</svg>`,
        { headers: { "Content-Type": "image/svg+xml" } },
      );
    }
  };
}
