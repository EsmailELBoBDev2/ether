"use strict";
// Parents Guide: an Ether hosted plugin (QuickJS, synchronous host calls).
//
// Layers, kept apart on purpose:
//   providers   – each source fetches and parses its own wire format into a
//                 ProviderReport (no UI knowledge).
//   merge       – combines reports into one TitleGuide record: per-source
//                 severities kept verbatim, duplicates merged, conflicts kept.
//   cache       – plugin KV, keyed by title identity; stale-while-refresh.
//   surfaces    – poster badge labels and the console title panel ViewSpec.
//
// No network call ever happens while Ether draws posters: badges are pushed
// with ether.badges.set after a guide is fetched.

var PLUGIN_VERSION = "0.2.1";
var SCHEMA_VERSION = 1;
var BADGE_SET = "content";
var MAX_ITEMS_PER_CATEGORY = 200;
var MAX_TEXT = 1200;
var NOT_FOUND_TTL_MS = 7 * 86400000;
var LOCK_MS = 60000;
var JOB_TITLES_PER_RUN = 25;

var CATEGORIES = [
  { id: "sex", name: "Sex & Nudity", badge: "SEX" },
  { id: "violence", name: "Violence & Gore", badge: "VIOLENCE" },
  { id: "profanity", name: "Profanity", badge: "PROFANITY" },
  { id: "substances", name: "Alcohol, Drugs & Smoking", badge: "DRUGS" },
  { id: "frightening", name: "Frightening & Intense Scenes", badge: "INTENSE" }
];
// none < mild < moderate < severe. "unknown" is the absence of a band, never 0.
var BAND_RANK = { none: 0, mild: 1, moderate: 2, severe: 3 };
var BAND_LABEL = { none: "None", mild: "Mild", moderate: "Moderate", severe: "Severe", unknown: "Unknown" };
var BAND_BADGE = { mild: "MILD", moderate: "MOD.", severe: "SEVERE" };
var BAND_VARIANT = { none: "success", mild: "secondary", moderate: "warning", severe: "destructive", unknown: "outline" };

// ---------------------------------------------------------------- utilities

function ok(body, status) { return { status: status || 200, body: body }; }
function fail(code, message, status, extra) {
  var err = { code: code, message: message };
  if (extra) for (var k in extra) err[k] = extra[k];
  return { status: status || 400, body: { error: err } };
}
function bodyOf(req) {
  if (typeof req.body === "string") { try { return JSON.parse(req.body || "{}"); } catch (_) { return {}; } }
  return req.body && typeof req.body === "object" ? req.body : {};
}
function str(v) { return v == null ? "" : String(v); }
function now() { return Date.now(); }
function plog(level, msg) { try { ether.log(level, "[parentsguide] " + msg); } catch (_) {} }
function clampText(s) {
  s = str(s).replace(/\s+/g, " ").trim();
  return s.length > MAX_TEXT ? s.slice(0, MAX_TEXT - 1) + "…" : s;
}
function settings() {
  try { var s = ether.settings.get(); return s && typeof s === "object" ? s : {}; } catch (_) { return {}; }
}
function isEnabled() { return settings().enabled === true || settings().enabled === "true"; }
function clearBadgesWhenDisabled() {
  if (!isEnabled() || !(settings().posterBadges === true || settings().posterBadges === "true") || settings().badgeMinimum === "off") { try { ether.badges.clear(BADGE_SET); } catch (_) {} }
}
function settingNum(name, def, min, max) {
  var n = Number(settings()[name]);
  if (!isFinite(n) || n < min || n > max) return def;
  return n;
}
function kvGetJSON(key) {
  var raw;
  try { raw = ether.kv.get(key); } catch (e) { plog("warn", "kv.get " + key + " failed: " + errMsg(e)); return null; }
  if (raw == null || raw === "") return null;
  try { return JSON.parse(raw); } catch (_) { return null; }
}
function kvPutJSON(key, value) {
  try { ether.kv.put(key, JSON.stringify(value)); return true; }
  catch (e) { plog("warn", "kv.put " + key + " failed: " + errMsg(e)); return false; }
}
function kvDelete(key) { try { ether.kv.delete(key); } catch (_) {} }
function kvList(prefix) { try { var l = ether.kv.list(prefix); return Array.isArray(l) ? l : []; } catch (_) { return []; } }
function errMsg(e) { return str(e && e.message || e).slice(0, 300); }
function header(res, name) {
  var h = res && res.headers;
  if (!h || typeof h !== "object") return "";
  var want = name.toLowerCase();
  for (var k in h) if (k.toLowerCase() === want) return str(h[k]);
  return "";
}
function ago(ms) {
  if (!ms) return "never";
  var d = Math.max(0, now() - ms);
  var m = Math.floor(d / 60000);
  if (m < 1) return "just now";
  if (m < 60) return m + " min ago";
  var h = Math.floor(m / 60);
  if (h < 48) return h + " h ago";
  return Math.floor(h / 24) + " days ago";
}
function plural(n, one, many) { return n + " " + (n === 1 ? one : many); }

// ------------------------------------------------------------ title identity

// Ether passes type "movie" or "show" (TitleInspector title.type). Episodes and
// seasons are not title.panel records; seasons are a provider query option.
function titleIds(q) {
  q = q || {};
  var type = str(q.type).toLowerCase();
  if (type === "series" || type === "tv") type = "show";
  if (type !== "movie" && type !== "show") type = "";
  var tmdb = Number(q.tmdbId || q.tmdb || 0);
  if (!isFinite(tmdb) || tmdb <= 0 || Math.floor(tmdb) !== tmdb) tmdb = 0;
  var imdb = str(q.imdbId || q.imdb).trim().toLowerCase();
  if (!/^tt\d{5,10}$/.test(imdb)) imdb = "";
  var season = Number(q.season || 0);
  if (!isFinite(season) || season < 0 || season > 500 || Math.floor(season) !== season) season = 0;
  return { type: type, tmdb: tmdb, imdb: imdb, season: season, title: str(q.title || q.titleText || q.name).trim(), year: Number(q.year || 0) || 0 };
}
function idsUsable(ids) { return !!(ids.type && ids.imdb); }
// Primary cache key prefers TMDB (Ether's own key space); IMDb is an alias.
function cacheKey(ids) {
  var suffix = ids.season ? ":s" + ids.season : "";
  return ids.tmdb ? "t:" + ids.type + ":tmdb:" + ids.tmdb + suffix : "t:" + ids.type + ":imdb:" + ids.imdb + suffix;
}
function aliasKey(ids) {
  return ids.tmdb && ids.imdb ? "a:" + ids.type + ":imdb:" + ids.imdb + (ids.season ? ":s" + ids.season : "") : "";
}
// A cached record is invalid when Ether's metadata now names a different ID
// than the one it was fetched for (re-match, merged titles, corrected IMDb).
function idsChanged(record, ids) {
  var r = record && record.ids || {};
  if (ids.tmdb && r.tmdb && ids.tmdb !== r.tmdb) return true;
  if (ids.imdb && r.imdb && ids.imdb !== r.imdb) return true;
  if (ids.imdb && !r.imdb && r.lookedUpBy === "tmdb") return false;
  return false;
}

// ---------------------------------------------------------------- severity

function bandFromText(t) {
  var s = str(t).trim().toLowerCase();
  if (s === "none" || s === "no" || s === "clean") return "none";
  if (s === "mild" || s === "low") return "mild";
  if (s === "moderate" || s === "medium") return "moderate";
  if (s === "severe" || s === "high" || s === "extreme") return "severe";
  return null;
}
function maxBand(a, b) {
  if (!a) return b || null;
  if (!b) return a;
  return BAND_RANK[a] >= BAND_RANK[b] ? a : b;
}

// --------------------------------------------------------- category mapping

var CATEGORY_RULES = [
  ["sex", /\b(sex|sexual|nud|naked|erotic|intercourse|rape|sexual[- ]assault|incest|lewd|innuendo|kiss)/i],
  ["substances", /\b(alcohol|drink|drunk|drug|smok|cigar|tobacco|vap|substance|overdose|marijuana|cocaine|heroin|addict|pill)/i],
  ["profanity", /\b(profan|language|swear|curse|cursing|slur|obscen|f-word|expletive|crude)/i],
  ["frightening", /\b(fright|scar|horror|jump|intense|disturb|suicid|self[- ]harm|panic|terror|creep|claustro|phobia|grief|trauma|peril|nightmare)/i],
  ["violence", /\b(violen|gore|blood|kill|murder|death|dies|torture|abuse|weapon|gun|shoot|stab|fight|war|assault|injur|corpse|animal[- ]harm|beat)/i]
];
// Group first (a provider's own grouping is the strongest signal), then slug
// and name. Unmapped categories are kept under "other", never dropped.
function mapCategory(cat) {
  cat = cat || {};
  var probes = [str(cat.group), str(cat.slug).replace(/[-_]/g, " "), str(cat.name)];
  for (var p = 0; p < probes.length; p++) {
    if (!probes[p]) continue;
    for (var i = 0; i < CATEGORY_RULES.length; i++) if (CATEGORY_RULES[i][1].test(probes[p])) return CATEGORY_RULES[i][0];
  }
  return "other";
}

// ---------------------------------------------------------------- providers

function ProviderError(code, message, extra) {
  this.code = code; this.message = message;
  if (extra) for (var k in extra) this[k] = extra[k];
}
ProviderError.prototype = Object.create(Error.prototype);

// One HTTP call with a timeout, one immediate retry for transient failures,
// and response validation. Throws ProviderError with a stable code.
function providerFetch(provider, url, headers, requestOptions) {
  requestOptions = requestOptions || {};
  var lastErr = null;
  for (var attempt = 0; attempt < 2; attempt++) {
    if (!takeToken(provider)) throw new ProviderError("rate_limited", "Local request budget for " + provider.name + " is used up for this minute.", { retryAfterSec: 60 });
    var res;
    try {
      var request = { method: requestOptions.method || "GET", url: url, headers: headers, timeoutMs: provider.timeoutMs || 8000 };
      if (requestOptions.body != null) request.body = requestOptions.body;
      res = ether.http.fetch(request);
    } catch (e) {
      var m = errMsg(e);
      lastErr = new ProviderError(/timeout|deadline/i.test(m) ? "timeout" : "network", provider.name + " did not answer (" + (/timeout|deadline/i.test(m) ? "timed out" : "network error") + ").");
      continue;
    }
    var status = res && Number(res.status) || 0;
    if (status === 401 || status === 403) throw new ProviderError("auth", provider.name + " refused the request (HTTP " + status + ").", { status: status });
    if (status === 404) throw new ProviderError("not_found", provider.name + " has no entry for this title.", { status: 404 });
    if (status === 429) {
      var ra = Number(header(res, "Retry-After"));
      throw new ProviderError("rate_limited", provider.name + " is rate limiting requests.", { status: 429, retryAfterSec: isFinite(ra) && ra > 0 ? Math.min(ra, 3600) : 120 });
    }
    if (status >= 500 || status === 0) {
      lastErr = new ProviderError("upstream_unavailable", provider.name + " returned HTTP " + status + ".", { status: status });
      continue;
    }
    if (status < 200 || status >= 300) throw new ProviderError("upstream_unavailable", provider.name + " returned HTTP " + status + ".", { status: status });
    var body = str(res.body);
    if (body.length > 4 * 1024 * 1024) throw new ProviderError("bad_response", provider.name + " sent an oversized response.");
    try {
      var parsed = JSON.parse(body);
      if (!parsed || typeof parsed !== "object") throw new Error("not an object");
      return parsed;
    } catch (_) {
      throw new ProviderError("bad_response", provider.name + " returned malformed JSON.");
    }
  }
  throw lastErr || new ProviderError("upstream_unavailable", provider.name + " is unavailable.");
}

// IMDb's web GraphQL request stays in this plugin; Ether core never calls it.
var imdb = {
  id: "imdb",
  name: "IMDb Parents Guide",
  homepage: "https://www.imdb.com/",
  attribution: "IMDb Parents Guide (imdb.com)",
  endpoint: "https://api.graphql.imdb.com/",
  timeoutMs: 30000,
  configured: function () { return true; },
  headers: function () {
    return {
      "User-Agent": "Mozilla/5.0",
      "Content-Type": "application/json",
      "Accept": "application/json",
      "Origin": "https://www.imdb.com",
      "Referer": "https://www.imdb.com/",
      "x-imdb-client-name": "imdb-web-next"
    };
  },
  query: function (imdbId) {
    return 'query { title(id: "' + imdbId + '") { id titleText { text } parentsGuide { categories { category { text } severity { text } guideItems(first: 100) { edges { node { ... on ParentsGuideItem { isSpoiler text { plainText } } } } } } } } }';
  },
  fetch: function (ids) {
    if (!/^tt\d{5,10}$/.test(ids.imdb)) throw new ProviderError("not_found", "This title has no usable IMDb ID.");
    var result = providerFetch(this, this.endpoint, this.headers(), { method: "POST", body: JSON.stringify({ query: this.query(ids.imdb) }) });
    if (Array.isArray(result.errors) && result.errors.length) {
      var message = result.errors[0] && result.errors[0].message;
      throw new ProviderError("upstream_unavailable", "IMDb GraphQL error: " + clampText(message || "request rejected"));
    }
    return parseIMDbGuide(result, ids);
  }
};

// Common Sense Media fallback. The HTML request mirrors the working curl
// shape; numeric CSM ratings are normalized to the same bands as IMDb.
function htmlDecode(s) { return str(s).replace(/&nbsp;/gi, " ").replace(/&#39;|&#x27;|&apos;/gi, "'").replace(/&quot;|&#x22;/gi, '"').replace(/&amp;/gi, "&").replace(/&lt;/gi, "<").replace(/&gt;/gi, ">"); }
function htmlText(s) { return clampText(htmlDecode(str(s).replace(/<script[\s\S]*?<\/script>/gi, "").replace(/<style[\s\S]*?<\/style>/gi, "").replace(/<[^>]+>/g, " "))); }
function csmSlug(title) { return str(title).toLowerCase().replace(/&/g, " and ").replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, ""); }
function csmBandLabel(score) { score = Number(score); return score <= 0 ? "None" : score === 1 ? "Mild" : score === 2 ? "Moderate" : "Severe"; }
var csm = {
  id: "commonsensemedia", name: "Common Sense Media", homepage: "https://www.commonsensemedia.org/",
  attribution: "Common Sense Media Parents Guide (commonsensemedia.org)", timeoutMs: 30000,
  configured: function () { return true; },
  headers: function () { return { "User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131 Safari/537.36", "Accept": "text/html,application/xhtml+xml" }; },
  fetch: function (ids) {
    var slug = csmSlug(ids.title);
    if (!slug) throw new ProviderError("not_found", "Common Sense Media needs the title name to search its review page.");
    var url = "https://www.commonsensemedia.org/movie-reviews/" + slug;
    var res;
    try { res = ether.http.fetch({ method: "GET", url: url, headers: this.headers(), timeoutMs: this.timeoutMs }); } catch (_) { throw new ProviderError("network", this.name + " did not answer."); }
    var status = res && Number(res.status) || 0;
    if (status === 404) throw new ProviderError("not_found", this.name + " has no review for this title.");
    if (status < 200 || status >= 300) throw new ProviderError("upstream_unavailable", this.name + " returned HTTP " + status + ".", { status: status });
    return parseCSMGuide(str(res.body), ids, url);
  }
};

// Kids-In-Mind has no IMDb/TMDB endpoint. Use conservative title/year page
// candidates and accept a page only when its body contains the exact title
// and year, avoiding false matches from guessed slugs.
function kimSlug(title) { return str(title).toLowerCase().replace(/&/g, " and ").replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").replace(/^(the|a|an)-/, ""); }
function kimBand(score) { score = Number(score); return score <= 0 ? "None" : score <= 3 ? "Mild" : score <= 6 ? "Moderate" : "Severe"; }
var kidsInMind = {
  id: "kidsinmind", name: "Kids-In-Mind", homepage: "https://kids-in-mind.com/", attribution: "Kids-In-Mind Parents Guide (kids-in-mind.com)", timeoutMs: 30000,
  configured: function () { return true; },
  headers: function () { return { "User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131 Safari/537.36", "Accept": "text/html,application/xhtml+xml" }; },
  fetch: function (ids) {
    if (!ids.title) throw new ProviderError("not_found", "Kids-In-Mind needs the title name to search its review pages.");
    var slug = kimSlug(ids.title), letter = slug.charAt(0), candidates = [slug];
    if (str(ids.title).toLowerCase().indexOf("the ") === 0) candidates.push(kimSlug(str(ids.title).slice(4)));
    var body = "", url = "";
    for (var i = 0; i < candidates.length; i++) {
      url = "https://kids-in-mind.com/" + letter + "/" + candidates[i] + "-parents-guide-movie-review-rating.htm";
      var res; try { res = ether.http.fetch({ method: "GET", url: url, headers: this.headers(), timeoutMs: this.timeoutMs }); } catch (_) { continue; }
      if (Number(res && res.status) !== 200) continue;
      body = str(res.body);
      var titleRe = new RegExp("\\b" + str(ids.title).trim().replace(/[.*+?^${}()|[\\]\\\\]/g, "\\\\$&") + "\\b", "i");
      if (titleRe.test(body) && (!ids.year || new RegExp("\\b" + ids.year + "\\b").test(body))) break;
      body = "";
    }
    if (!body) throw new ProviderError("not_found", "Kids-In-Mind has no verified review for this title.");
    return parseKidsInMind(body, ids, url);
  }
};
function parseKidsInMind(body, ids, url) {
  var report = newReport("kidsinmind", "Kids-In-Mind", kidsInMind.attribution, url), sections = [["sex", /SEX\/NUDITY\s+(\d+)/i], ["violence", /VIOLENCE\/GORE\s+(\d+)/i], ["profanity", /(?:LANGUAGE|PROFANITY)\s+(\d+)/i], ["substances", /SUBSTANCE USE/i]], found = 0;
  for (var i = 0; i < sections.length; i++) {
    var m = sections[i][1].exec(body); if (!m) continue;
    var start = m.index, end = body.length;
    for (var j = 0; j < sections.length; j++) { var next = sections[j][1].exec(body.slice(start + 1)); if (next) end = Math.min(end, start + 1 + next.index); }
    var c = reportCategory(report, sections[i][0], sections[i][0]);
    if (m[1] != null) c.severityText = kimBand(Number(m[1]));
    addReportItem(report, sections[i][0], { sourceCategory: sections[i][0], text: htmlText(body.slice(start, end)), spoiler: false, lang: null, severity: null }); found++;
  }
  if (!found) throw new ProviderError("not_found", "Kids-In-Mind returned no recognizable content sections.");
  finishReport(report, function (c) { return { original: c.severityText || null, band: bandFromText(c.severityText) }; });
  return report;
}
function parseCSMGuide(body, ids, url) {
  var sections = [["sex", /Sex, Romance(?: &amp;| &) Nudity/i, "sex"], ["violence", /Violence(?: &amp;| &) Scariness/i, "violence"], ["profanity", /Language/i, "language"], ["substances", /Drinking, Drugs(?: &amp;| &) Smoking/i, "drugs"]];
  var report = newReport("commonsensemedia", "Common Sense Media", csm.attribution, url), found = 0;
  for (var i = 0; i < sections.length; i++) {
    var start = body.search(sections[i][1]); if (start < 0) continue;
    var end = body.length;
    for (var j = 0; j < sections.length; j++) if (j !== i) { var n = body.slice(start + 20).search(sections[j][1]); if (n >= 0) end = Math.min(end, start + 20 + n); }
    var c = reportCategory(report, sections[i][0], sections[i][2]);
    var scoreMatch = body.match(new RegExp("csm_review_rating_details_" + sections[i][2] + "\\s*[:=]\\s*(null|[0-4])", "i"));
    if (scoreMatch && scoreMatch[1] !== "null") { c.severityText = csmBandLabel(Number(scoreMatch[1])); c.explicitNone = Number(scoreMatch[1]) === 0; }
    addReportItem(report, sections[i][0], { sourceCategory: sections[i][2], text: htmlText(body.slice(start, end)), spoiler: false, lang: null, severity: null }); found++;
  }
  if (!found) throw new ProviderError("not_found", "Common Sense Media has no recognizable Parents Guide sections for this title.");
  finishReport(report, function (c) { return { original: c.severityText || null, band: bandFromText(c.severityText) }; });
  return report;
}

function parseIMDbGuide(payload, ids) {
  var data = payload && payload.data && typeof payload.data === "object" ? payload.data : {};
  var title = data.title;
  if (!title) throw new ProviderError("not_found", "IMDb has no title for this ID.");
  var guide = title.parentsGuide;
  if (!guide || !Array.isArray(guide.categories)) throw new ProviderError("not_found", "IMDb has no Parents Guide for this title.");
  var report = newReport("imdb", "IMDb Parents Guide", imdb.attribution, "https://www.imdb.com/title/" + ids.imdb + "/parentalguide/");
  report.titleText = clampText(title.titleText && title.titleText.text);
  report.externalIds = { tmdb: ids.tmdb || 0, imdb: ids.imdb };
  for (var i = 0; i < guide.categories.length; i++) {
    var source = guide.categories[i];
    if (!source || typeof source !== "object") continue;
    var name = clampText(source.category && source.category.text);
    if (!name) continue;
    var id = mapCategory({ name: name });
    var c = reportCategory(report, id, name);
    var severity = source.severity && source.severity.text;
    if (severity != null && str(severity).trim()) {
      c.severityText = clampText(severity);
      if (bandFromText(severity) === "none") c.explicitNone = true;
    }
    var edges = source.guideItems && Array.isArray(source.guideItems.edges) ? source.guideItems.edges : [];
    for (var j = 0; j < edges.length; j++) {
      var node = edges[j] && edges[j].node;
      if (!node) continue;
      var text = node.text && node.text.plainText;
      addReportItem(report, id, {
        sourceCategory: name,
        text: clampText(text),
        spoiler: typeof node.isSpoiler === "boolean" ? node.isSpoiler : null,
        lang: null,
        severity: null
      });
    }
  }
  finishReport(report, function (c) {
    if (c.severityText == null) return { original: null, band: null };
    return { original: c.severityText, band: bandFromText(c.severityText) };
  });
  return report;
}

// Parser for providers that use IMDb-style text severities ("None", "Mild",
// "Moderate", "Severe") with per-item spoiler flags. Used by fixture-backed
// tests; no network provider in this build emits this shape.
function parseTextSeverityGuide(providerId, providerName, attribution, payload) {
  var report = newReport(providerId, providerName, attribution, "");
  if (!payload || typeof payload !== "object" || !Array.isArray(payload.categories)) throw new ProviderError("bad_response", providerName + " returned no category list.");
  report.titleText = clampText(payload.title);
  for (var i = 0; i < payload.categories.length; i++) {
    var c = payload.categories[i];
    if (!c || typeof c !== "object") continue;
    var id = mapCategory({ name: c.name, slug: c.id });
    var rc = reportCategory(report, id, clampText(c.name));
    var band = bandFromText(c.severity);
    if (c.severity != null && str(c.severity) !== "") {
      rc.severityText = str(c.severity);
      if (band === "none") rc.explicitNone = true;
    }
    var items = Array.isArray(c.items) ? c.items : [];
    for (var j = 0; j < items.length; j++) {
      var it = items[j];
      if (!it || typeof it !== "object") continue;
      addReportItem(report, id, { sourceCategory: clampText(c.name), text: clampText(it.text), spoiler: typeof it.spoiler === "boolean" ? it.spoiler : null, lang: str(it.lang) || null, severity: null });
    }
  }
  finishReport(report, function (c) {
    if (c.severityText == null) return { original: null, band: null };
    return { original: c.severityText, band: bandFromText(c.severityText) };
  });
  return report;
}

function newReport(id, name, attribution, homepage) {
  return { provider: id, providerName: name, attribution: attribution, homepage: homepage, status: "ok", fetchedAt: now(), titleText: "", categories: {} };
}
function reportCategory(report, id, sourceName) {
  var c = report.categories[id];
  if (!c) c = report.categories[id] = { items: [], sourceNames: [], severityValue: null };
  if (sourceName && c.sourceNames.indexOf(sourceName) < 0) c.sourceNames.push(sourceName);
  return c;
}
function addReportItem(report, id, item) {
  var c = reportCategory(report, id, item.sourceCategory);
  if (item.severity != null && (c.severityValue == null || item.severity > c.severityValue)) c.severityValue = item.severity;
  if (!item.text) return;
  if (c.items.length >= MAX_ITEMS_PER_CATEGORY) { c.truncated = true; return; }
  c.items.push({ text: item.text, spoiler: item.spoiler, lang: item.lang, verified: item.verified == null ? null : item.verified, sourceCategory: item.sourceCategory || "" });
}
// Coverage per category for one source:
//   complete – a severity and its descriptions came back
//   partial  – a severity without descriptions, descriptions without a
//              severity, or a list the plugin had to truncate
//   missing  – the source said nothing (stays Unknown, never None)
function finishReport(report, severityOf) {
  for (var id in report.categories) {
    var c = report.categories[id];
    var s = severityOf(c);
    c.severityOriginal = s.original;
    c.band = s.band;
    if (c.explicitNone) c.coverage = "complete";
    else if (s.original != null && c.items.length && !c.truncated) c.coverage = "complete";
    else if (s.original != null || c.items.length) c.coverage = "partial";
    else c.coverage = "missing";
  }
}

var PROVIDERS = [imdb, csm, kidsInMind];

// ------------------------------------------------------- provider isolation

function providerState(p) { return kvGetJSON("p:" + p.id) || { failures: 0 }; }
function saveProviderState(p, s) { kvPutJSON("p:" + p.id, s); }
function providerBlocked(p) {
  var s = providerState(p);
  return s.backoffUntil && s.backoffUntil > now() ? s : null;
}
function recordProviderSuccess(p) {
  var s = providerState(p);
  s.failures = 0; s.backoffUntil = 0; s.lastOkAt = now(); s.lastError = ""; s.lastCode = "";
  saveProviderState(p, s);
}
// Exponential backoff per provider (1, 2, 4 … min, capped at 6 h); auth
// failures wait 6 h straight away; 429 honours Retry-After. One provider's
// failure never blocks another.
function recordProviderFailure(p, err) {
  if (err.code === "not_found") return;
  var s = providerState(p);
  s.failures = (s.failures || 0) + 1;
  var wait;
  if (err.code === "auth") wait = 6 * 3600000;
  else if (err.code === "rate_limited" && err.retryAfterSec) wait = err.retryAfterSec * 1000;
  else wait = Math.min(6 * 3600000, 60000 * Math.pow(2, Math.min(s.failures - 1, 9)));
  s.backoffUntil = now() + wait;
  s.lastError = str(err.message).slice(0, 300);
  s.lastCode = err.code || "error";
  s.lastErrorAt = now();
  saveProviderState(p, s);
}
// Token bucket in KV, per provider, sized by the owner's requests/minute.
function takeToken(p) {
  var cap = settingNum("requestsPerMinute", 20, 1, 120);
  var key = "rl:" + p.id;
  var b = kvGetJSON(key) || { tokens: cap, at: now() };
  var t = now();
  b.tokens = Math.min(cap, b.tokens + ((t - b.at) / 60000) * cap);
  b.at = t;
  if (b.tokens < 1) { kvPutJSON(key, b); return false; }
  b.tokens -= 1;
  kvPutJSON(key, b);
  return true;
}

// -------------------------------------------------------------------- merge

function normText(s) {
  return str(s).toLowerCase().normalize("NFKC").replace(/[^\p{L}\p{N}]+/gu, " ").trim();
}

// Combine provider reports into one guide. Source severities are kept per
// source; Ether's estimate is the highest band any source reports and is
// labelled as an estimate. Disagreeing sources set conflict: true.
function mergeReports(ids, reports, failures) {
  var guide = {
    schema: SCHEMA_VERSION,
    ids: { type: ids.type, tmdb: ids.tmdb, imdb: ids.imdb, season: ids.season || 0 },
    title: "",
    fetchedAt: now(),
    sources: [],
    categories: [],
    other: []
  };
  for (var r = 0; r < reports.length; r++) {
    var rep = reports[r];
    if (!guide.title && rep.titleText) guide.title = rep.titleText;
    guide.sources.push({ provider: rep.provider, name: rep.providerName, attribution: rep.attribution, homepage: rep.homepage, status: rep.status, fetchedAt: rep.fetchedAt, message: rep.message || "" });
  }
  for (var f = 0; f < (failures || []).length; f++) guide.sources.push(failures[f]);
  var ids5 = CATEGORIES.map(function (c) { return c.id; });
  var all = ids5.concat(["other"]);
  for (var i = 0; i < all.length; i++) {
    var id = all[i];
    var def = CATEGORIES.filter(function (c) { return c.id === id; })[0] || { id: "other", name: "Other warnings", badge: "" };
    var cat = { id: id, name: def.name, sources: [], items: [], estimate: null, conflict: false, coverage: "missing", explicitNone: false, declaredCount: 0, truncated: false };
    var seen = {};
    var bands = {};
    for (var k = 0; k < reports.length; k++) {
      var rc = reports[k].categories[id];
      if (!rc) continue;
      cat.sources.push({ provider: reports[k].provider, name: reports[k].providerName, original: rc.severityOriginal, band: rc.band, coverage: rc.coverage, count: rc.items.length, declaredCount: rc.declaredCount || 0, sourceNames: rc.sourceNames.slice(0, 12) });
      if (rc.band) { bands[rc.band] = true; cat.estimate = maxBand(cat.estimate, rc.band); }
      if (rc.explicitNone) cat.explicitNone = true;
      if (rc.truncated) cat.truncated = true;
      cat.declaredCount = Math.max(cat.declaredCount, rc.declaredCount || 0);
      if (rc.coverage === "complete") cat.coverage = "complete";
      else if (rc.coverage === "partial" && cat.coverage !== "complete") cat.coverage = "partial";
      for (var n = 0; n < rc.items.length; n++) {
        var it = rc.items[n];
        var key = normText(it.text);
        if (!key) continue;
        if (seen[key] != null) {
          // Duplicate: one entry, every source credited, spoiler if any says so.
          var ex = cat.items[seen[key]];
          if (ex.providers.indexOf(reports[k].provider) < 0) ex.providers.push(reports[k].provider);
          if (it.spoiler === true) ex.spoiler = true;
          else if (ex.spoiler == null && it.spoiler === false) ex.spoiler = false;
          ex.duplicates++;
          continue;
        }
        seen[key] = cat.items.length;
        cat.items.push({ text: it.text, spoiler: it.spoiler, lang: it.lang, verified: it.verified, sourceCategory: it.sourceCategory, providers: [reports[k].provider], duplicates: 0 });
      }
    }
    cat.conflict = Object.keys(bands).length > 1;
    // An explicit None from one source and a real band from another is a
    // conflict, not a None.
    if (cat.explicitNone && cat.estimate && cat.estimate !== "none") cat.conflict = true;
    if (id === "other") { if (cat.sources.length) guide.other.push(cat); }
    else guide.categories.push(cat);
  }
  return guide;
}

// -------------------------------------------------------------------- cache

function refreshMs() { return settingNum("refreshDays", 30, 1, 365) * 86400000; }

function readCache(ids) {
  var rec = kvGetJSON(cacheKey(ids));
  if (!rec && ids.imdb && !ids.tmdb) return null;
  if (!rec && ids.imdb) {
    // The title may have been cached under its IMDb ID before Ether knew the
    // TMDB ID; adopt it.
    var legacy = kvGetJSON("t:" + ids.type + ":imdb:" + ids.imdb + (ids.season ? ":s" + ids.season : ""));
    if (legacy) rec = legacy;
  }
  if (!rec || rec.schema !== SCHEMA_VERSION) return null;
  if (idsChanged(rec, ids)) return null;
  return rec;
}
function writeCache(ids, rec) {
  kvPutJSON(cacheKey(ids), rec);
  var a = aliasKey(ids);
  if (a) { try { ether.kv.put(a, cacheKey(ids)); } catch (_) {} }
}
function isStale(rec) {
  if (!rec) return true;
  if (rec.state === "not_found") return now() - rec.fetchedAt > NOT_FOUND_TTL_MS;
  if (rec.state === "error") return now() >= (rec.retryAt || 0);
  return now() - rec.fetchedAt > refreshMs();
}
function enqueue(ids) {
  var key = "q:" + cacheKey(ids).slice(2);
  kvPutJSON(key, { ids: ids, at: now() });
}
function locked(ids) {
  var l = kvGetJSON("lock:" + cacheKey(ids));
  return !!(l && l.until > now());
}
function lock(ids) { kvPutJSON("lock:" + cacheKey(ids), { until: now() + LOCK_MS }); }
function unlock(ids) { kvDelete("lock:" + cacheKey(ids)); }

// Fetch every configured provider for one title, isolate failures, merge,
// cache and push badges. Returns the stored record.
function refreshTitle(ids, opts) {
  opts = opts || {};
  var providers = opts.providers || PROVIDERS;
  var reports = [], failures = [], anyNotFound = false, anyTried = false, anyConfigured = false;
  var soonest = 0;
  lock(ids);
  try {
    for (var i = 0; i < providers.length; i++) {
      var p = providers[i];
      if ((p.id === "commonsensemedia" || p.id === "kidsinmind") && reports.length) continue;
      if (!p.configured()) continue;
      anyConfigured = true;
      var blocked = providerBlocked(p);
      if (blocked) {
        failures.push({ provider: p.id, name: p.name, status: "backoff", message: blocked.lastError || "Waiting before retrying.", retryAt: blocked.backoffUntil });
        soonest = soonest ? Math.min(soonest, blocked.backoffUntil) : blocked.backoffUntil;
        continue;
      }
      anyTried = true;
      try {
        var rep = p.fetch(ids);
        reports.push(rep);
        recordProviderSuccess(p);
      } catch (e) {
        var err = e instanceof ProviderError ? e : new ProviderError("bad_response", p.name + " failed: " + errMsg(e));
        if (err.code === "not_found") { anyNotFound = true; failures.push({ provider: p.id, name: p.name, status: "not_found", message: err.message }); continue; }
        recordProviderFailure(p, err);
        plog("warn", p.id + " " + err.code + ": " + err.message);
        var st = providerState(p);
        failures.push({ provider: p.id, name: p.name, status: err.code, message: err.message, retryAt: st.backoffUntil });
        soonest = soonest ? Math.min(soonest, st.backoffUntil) : st.backoffUntil;
      }
    }
  } finally { unlock(ids); }
  var prev = opts.previous || null;
  var rec;
  if (reports.length) {
    rec = mergeReports(ids, reports, failures);
    rec.state = "ok";
  } else if (!anyConfigured) {
    rec = { schema: SCHEMA_VERSION, ids: ids, state: "no_source", fetchedAt: now(), sources: [] };
    return rec; // nothing to cache: connecting a key should take effect at once
  } else if (anyNotFound && !failures.some(function (f) { return f.status !== "not_found"; })) {
    rec = { schema: SCHEMA_VERSION, ids: ids, state: "not_found", fetchedAt: now(), sources: failures };
  } else if (prev && prev.state === "ok") {
    // Keep serving the last good guide; note the failed refresh.
    prev.lastRefreshError = failures.map(function (f) { return f.name + ": " + f.message; }).join(" ");
    prev.lastRefreshAt = now();
    prev.retryAt = soonest || now() + 3600000;
    writeCache(ids, prev);
    return prev;
  } else {
    rec = { schema: SCHEMA_VERSION, ids: ids, state: "error", fetchedAt: now(), retryAt: soonest || now() + 600000, sources: failures, tried: anyTried };
  }
  writeCache(ids, rec);
  kvDelete("q:" + cacheKey(ids).slice(2));
  pushBadges(ids, rec);
  return rec;
}

// ------------------------------------------------------------------- badges

// Labels follow the SDK rules: at most 3, each 1–16 characters from
// [A-Z0-9 +&'./-]. Highest severity first, then category order.
function badgeLabels(rec, minimum) {
  if (!rec || rec.state !== "ok" || minimum === "off") return [];
  var min = BAND_RANK[minimum] || BAND_RANK.moderate;
  var picks = [];
  for (var i = 0; i < rec.categories.length; i++) {
    var c = rec.categories[i];
    if (!c.estimate || c.estimate === "none" || BAND_RANK[c.estimate] < min) continue;
    var def = CATEGORIES[i];
    picks.push({ rank: BAND_RANK[c.estimate], order: i, label: BAND_BADGE[c.estimate] + " " + def.badge });
  }
  picks.sort(function (a, b) { return b.rank - a.rank || a.order - b.order; });
  return picks.slice(0, 3).map(function (p) { return p.label; }).filter(validBadgeLabel);
}
function validBadgeLabel(l) { return /^[A-Z0-9 +&'./-]{1,16}$/.test(l); }
function pushBadges(ids, rec) {
  if (!isEnabled() || !(settings().posterBadges === true || settings().posterBadges === "true") || ids.season) return; // posters are per title; feature is opt-in
  var labels = badgeLabels(rec, str(settings().badgeMinimum || "moderate"));
  var title = { type: ids.type };
  if (ids.tmdb) title.tmdb = ids.tmdb;
  if (ids.imdb) title.imdb = ids.imdb;
  try { ether.badges.set(BADGE_SET, [{ title: title, labels: labels }]); }
  catch (e) { plog("warn", "badges.set failed: " + errMsg(e)); }
}

// ------------------------------------------------------------- title panel

function severityWord(c) {
  if (c.explicitNone && (!c.estimate || c.estimate === "none")) return "None";
  if (!c.estimate) return "Unknown";
  return BAND_LABEL[c.estimate];
}
function categoryMeta(c) {
  var parts = [];
  if (c.sources.length === 1) {
    var s = c.sources[0];
    parts.push(s.original ? s.original + " on " + s.name : "no severity from " + s.name);
  } else if (c.sources.length > 1) {
    parts.push(c.sources.map(function (s) { return s.name + " " + (s.original || "n/a"); }).join(" · "));
    parts.push("Ether estimate: " + severityWord(c) + (c.conflict ? " (sources disagree)" : ""));
  }
  var n = c.items.length;
  parts.push(n ? plural(n, "description", "descriptions") : (c.declaredCount ? c.declaredCount + " reported, none described" : "no descriptions"));
  var sp = c.items.filter(function (i) { return i.spoiler === true; }).length;
  if (sp) parts.push(plural(sp, "spoiler", "spoilers") + " hidden");
  parts.push(c.coverage === "complete" ? "complete" : c.coverage === "partial" ? "partial information" : "no information");
  if (c.truncated) parts.push("list shortened");
  return parts.join(" · ");
}
function summaryLine(rec) {
  var hits = rec.categories.filter(function (c) { return c.estimate && c.estimate !== "none"; })
    .sort(function (a, b) { return BAND_RANK[b.estimate] - BAND_RANK[a.estimate]; });
  var unknown = rec.categories.filter(function (c) { return !c.estimate && !c.explicitNone; }).length;
  var parts = hits.map(function (c) { return BAND_LABEL[c.estimate] + " " + c.name.toLowerCase(); });
  var nones = rec.categories.filter(function (c) { return c.explicitNone && (!c.estimate || c.estimate === "none"); }).length;
  if (nones) parts.push(plural(nones, "category", "categories") + " reported as none");
  if (unknown) parts.push(plural(unknown, "category", "categories") + " not covered (unknown, not “none”)");
  return parts.length ? parts.join(" · ") : "No content reported by the connected sources.";
}
function sourceLine(rec) {
  var ok = (rec.sources || []).filter(function (s) { return s.status === "ok"; });
  var names = ok.map(function (s) { return s.attribution || s.name; });
  var line = names.length ? names.join(" · ") : "No source";
  line += " · Updated " + ago(rec.fetchedAt);
  if (rec.lastRefreshError) line += " · Last refresh failed: " + rec.lastRefreshError;
  if (ok.length > 1) line += " · Overall levels are Ether's estimate, not an official rating";
  return line;
}
function itemRows(items, prefix) {
  return items.map(function (it, i) {
    var extra = [];
    if (it.providers && it.providers.length > 1) extra.push("reported by " + it.providers.length + " sources");
    if (it.verified === true) extra.push("verified");
    if (it.lang) extra.push(it.lang);
    return { key: prefix + i, text: "• " + it.text + (extra.length ? " (" + extra.join(", ") + ")" : "") };
  });
}

function stateView(message, tone, ids) {
  var body = [{ kind: "text", content: { $: "message" }, tone: tone || "muted" }];
  if (ids && idsUsable(ids)) body.push(refreshButton(ids));
  return { spec: { specVersion: 1, layout: "bare", header: [{ kind: "page-header", title: "$t:panel_label" }], body: body }, data: { message: message } };
}
function refreshButton(ids) {
  var params = { type: ids.type };
  if (ids.tmdb) params.tmdbId = String(ids.tmdb);
  if (ids.imdb) params.imdbId = ids.imdb;
  return { kind: "widget", widget: "ether.actionButton", props: { label: "Refresh now", action: "refresh", params: params, variant: "outline" } };
}

function guideView(rec, q) {
  var hideAll = settings().hideAllDescriptions === true || settings().hideAllDescriptions === "true";
  var tab = str(q.pg) || "summary";
  var data = { title: rec.title || "Parents Guide", summary: summaryLine(rec), sources: sourceLine(rec), cats: [], current: null };
  var tabs = [{ key: "summary", label: "Summary" }];
  var allCats = rec.categories.concat(rec.other || []);
  for (var i = 0; i < allCats.length; i++) {
    var c = allCats[i];
    var word = severityWord(c);
    data.cats.push({ key: c.id, title: c.name + " — " + word, band: word, variant: BAND_VARIANT[word.toLowerCase()] || "outline", meta: categoryMeta(c) });
    tabs.push({ key: c.id, label: ({ sex: "Sex", violence: "Violence", profanity: "Language", substances: "Substances", frightening: "Fear", other: "Other" })[c.id] || c.name });
  }
  var body = [
    { kind: "text", content: { $: "summary" }, tone: "strong" },
    { kind: "text", content: { $: "sources" }, tone: "muted" }
  ];
  var inner;
  var cur = allCats.filter(function (c) { return c.id === tab; })[0];
  if (!cur) {
    inner = [{ kind: "repeat", items: { $: "cats" }, itemKey: { $: "key" }, blocks: [
      { kind: "heading", level: 3, content: { $: "title" } },
      { kind: "widget", widget: "ether.badge", props: { label: { $: "band" }, variant: { $: "variant" } } },
      { kind: "text", content: { $: "meta" }, tone: "muted" }
    ] }];
  } else {
    var word2 = severityWord(cur);
    var shown = cur.items.filter(function (it) { return !hideAll && it.spoiler !== true; });
    var hidden = cur.items.filter(function (it) { return hideAll || it.spoiler === true; });
    data.current = {
      title: cur.name + " — " + word2, band: word2, variant: BAND_VARIANT[word2.toLowerCase()] || "outline", meta: categoryMeta(cur),
      shown: itemRows(shown, "s"), hidden: itemRows(hidden, "h"),
      empty: cur.coverage === "missing" ? "The connected sources have no information for this category. That does not mean it is free of such content." : "No descriptions were provided.",
      drawerTitle: cur.name + (hideAll ? " — descriptions" : " — spoilers"),
      drawerOpen: hideAll ? "Show " + plural(hidden.length, "description", "descriptions") : "Show " + plural(hidden.length, "spoiler", "spoilers")
    };
    inner = [
      { kind: "heading", level: 3, content: { $: "current.title" } },
      { kind: "widget", widget: "ether.badge", props: { label: { $: "current.band" }, variant: { $: "current.variant" } } },
      { kind: "text", content: { $: "current.meta" }, tone: "muted" },
      { kind: "repeat", items: { $: "current.shown" }, itemKey: { $: "key" }, blocks: [{ kind: "text", content: { $: "text" } }],
        empty: { text: hidden.length ? "All descriptions here are hidden until you reveal them." : { $: "current.empty" } } }
    ];
    if (hidden.length) {
      inner.push({ kind: "frame", frame: "ether.drawer", props: { title: { $: "current.drawerTitle" }, openLabel: { $: "current.drawerOpen" } }, blocks: [
        { kind: "repeat", items: { $: "current.hidden" }, itemKey: { $: "key" }, blocks: [{ kind: "text", content: { $: "text" } }] }
      ] });
    }
  }
  body.push({ kind: "frame", frame: "ether.tabs", props: { tabs: tabs, param: "pg" }, blocks: inner });
  body.push(refreshButton(rec.ids));
  return { spec: { specVersion: 1, layout: "bare", header: [{ kind: "page-header", title: { $: "title" } }], body: body }, data: data };
}

function routeDetail(req) {
  clearBadgesWhenDisabled();
  if (!isEnabled()) return ok({ detail: null });
  var ids = titleIds(req.query || {});
  if (!idsUsable(ids)) return ok({ detail: null });
  var rec = readCache(ids);
  var configured = PROVIDERS.some(function (p) { return p.configured(); });
  if (!rec) {
    if (!configured || locked(ids)) return ok({ detail: null });
    rec = refreshTitle(ids);
  } else if (isStale(rec) && configured) enqueue(ids);
  if (!rec || rec.state !== "ok") return ok({ detail: null });
  pushBadges(ids, rec);
  var categories = (rec.categories || []).concat(rec.other || []).map(function (c) {
    return { key: c.id, name: c.name, severity: severityWord(c), items: (c.items || []).map(function (item) {
      return { text: clampText(item.text), spoiler: item.spoiler === true };
    }) };
  });
  return ok({ detail: {
    key: "parents-guide", title: "Parents Guide", summary: summaryLine(rec),
    source: (rec.sources || []).filter(function (s) { return s.status === "ok"; }).map(function (s) { return s.attribution || s.name; }).join(" · ") || "IMDb Parents Guide",
    updatedAt: ago(rec.fetchedAt), categories: categories
  } });
}

function routeGuide(req) {
	clearBadgesWhenDisabled();
  if (!isEnabled()) {
    return ok(stateView("The content guide is off. Turn on “Show content guide” in this plugin’s settings to enable title guides and poster badges.", "muted"));
  }
  var q = req.query || {};
  var ids = titleIds(q);
  if (!idsUsable(ids)) return ok(stateView("This title has no IMDb ID yet, so no content guide can be looked up.", "muted"));
  var rec = readCache(ids);
  var configured = PROVIDERS.some(function (p) { return p.configured(); });
  if (!rec) {
    if (!configured) return ok(stateView("IMDb Parents Guide is not available right now.", "warning"));
    if (locked(ids)) return ok(stateView("Fetching the content guide… refresh in a moment.", "muted", ids));
    rec = refreshTitle(ids);
  } else if (isStale(rec) && configured) {
    enqueue(ids); // refreshed by the background job; show what we have now
  }
  pushBadges(ids, rec);
  var result = renderRecord(rec, q, ids);
  if (rec.state === "ok") result.detail = titleDetail(rec);
  return ok(result);
}
function titleDetail(rec) {
  var categories = (rec.categories || []).concat(rec.other || []).map(function (c) {
    return { key: c.id, name: c.name, severity: severityWord(c), items: (c.items || []).map(function (item) {
      return { text: clampText(item.text), spoiler: item.spoiler === true };
    }) };
  });
  return {
    key: "parents-guide", title: "Parents Guide", summary: summaryLine(rec),
    source: (rec.sources || []).filter(function (s) { return s.status === "ok"; }).map(function (s) { return s.attribution || s.name; }).join(" · ") || "IMDb Parents Guide",
    updatedAt: ago(rec.fetchedAt), categories: categories
  };
}
function renderRecord(rec, q, ids) {
  if (rec.state === "ok") return guideView(rec, q);
  if (rec.state === "no_source") return stateView("IMDb Parents Guide is not available right now.", "warning");
  if (rec.state === "not_found") return stateView("The connected sources have no content guide for this title yet (checked " + ago(rec.fetchedAt) + "). Unknown is not the same as no content.", "muted", ids);
  var why = (rec.sources || []).map(function (s) { return s.name + ": " + s.message; }).join(" ");
  return stateView("The content guide is unavailable right now. " + why + " Next try " + (rec.retryAt > now() ? "after " + new Date(rec.retryAt).toISOString().slice(11, 16) + " UTC" : "on the next refresh") + ".", "warning", ids);
}

// ------------------------------------------------------------- status page

function routeStatus() {
  clearBadgesWhenDisabled();
  var rows = PROVIDERS.map(function (p) {
    var s = providerState(p);
    var state = !p.configured() ? "Not connected" : s.backoffUntil > now() ? "Paused: " + (s.lastError || s.lastCode) : s.lastOkAt ? "Working (last success " + ago(s.lastOkAt) + ")" : "Connected, not used yet";
    return { key: p.id, label: p.name, value: state };
  });
  var cached = kvList("t:").length, queued = kvList("q:").length;
  var usage = {};
  try { usage = ether.badges.usage() || {}; } catch (_) {}
  var data = { cached: String(cached), queued: String(queued), badged: String(usage.titles || 0), providers: rows,
    note: "Source: IMDb Parents Guide. Categories, severities, and spoiler labels come from IMDb GraphQL." };
  var body = [
    { kind: "stat-tile", iconKey: "activity", accent: "primary", label: "$t:cached_guides", value: { $: "cached" } },
    { kind: "stat-tile", iconKey: "clock", accent: "primary", label: "$t:waiting_refresh", value: { $: "queued" } },
    { kind: "stat-tile", iconKey: "film", accent: "primary", label: "$t:posters_with_badges", value: { $: "badged" } },
    { kind: "panel", title: "$t:sources", blocks: [
      { kind: "repeat", items: { $: "providers" }, itemKey: { $: "key" }, blocks: [{ kind: "summary-line", label: { $: "label" }, value: { kind: "text", field: { $: "value" } } }] },
      { kind: "text", content: { $: "note" }, tone: "muted" }
    ] },
    { kind: "panel", title: "$t:maintenance", blocks: [
      { kind: "widget", widget: "ether.actionButton", props: { label: "$t:refresh_waiting_now", action: "runQueue" } },
      { kind: "widget", widget: "ether.actionButton", props: { label: "$t:clear_cache_badges", action: "clearCache", variant: "outline" } }
    ] }
  ];
  return ok({ title: "$t:status_page", spec: { specVersion: 1, layout: "detail", header: [{ kind: "page-header", title: "$t:status_page", description: "$t:status_description" }], body: body }, data: data });
}

// ---------------------------------------------------------------- jobs

function runQueue(limit) {
  clearBadgesWhenDisabled();
  if (!isEnabled()) return { refreshed: 0, waiting: 0, disabled: true };
  var keys = kvList("q:").slice(0, limit || JOB_TITLES_PER_RUN);
  var done = 0, skipped = 0;
  for (var i = 0; i < keys.length; i++) {
    if (!PROVIDERS.some(function (p) { return p.configured() && !providerBlocked(p); })) { skipped = keys.length - i; break; }
    var entry = kvGetJSON(keys[i]);
    if (!entry || !entry.ids) { kvDelete(keys[i]); continue; }
    var ids = titleIds({ type: entry.ids.type, tmdbId: entry.ids.tmdb, imdbId: entry.ids.imdb, season: entry.ids.season });
    if (!idsUsable(ids) || locked(ids)) { kvDelete(keys[i]); continue; }
    var prev = readCache(ids);
    if (prev && !isStale(prev)) { kvDelete(keys[i]); continue; }
    refreshTitle(ids, { previous: prev });
    kvDelete(keys[i]);
    done++;
  }
  return { refreshed: done, waiting: skipped };
}
function clearCache() {
  var prefixes = ["t:", "a:", "q:", "lock:", "p:", "rl:"];
  var n = 0;
  for (var i = 0; i < prefixes.length; i++) { var ks = kvList(prefixes[i]); for (var j = 0; j < ks.length; j++) { kvDelete(ks[j]); n++; } }
  try { ether.badges.clear(BADGE_SET); } catch (_) {}
  return n;
}

// ---------------------------------------------------------------- router

function handle(req) {
  var path = str(req && req.path);
  var body = bodyOf(req || {});
  try {
    if (path === "/ether/health") return ok({ status: "ok", reason: "" });
    if (path === "/ether/configure") { clearBadgesWhenDisabled(); return ok({ errors: {} }); }
    if (path === "/ether/test") {
      try {
        var ids = titleIds({ type: "movie", imdbId: "tt0111161" });
        var report = imdb.fetch(ids);
        recordProviderSuccess(imdb);
        return ok({ ok: true, message: "IMDb GraphQL answered for " + (report.titleText || "The Shawshank Redemption") + "." });
      } catch (e) {
        return ok({ ok: false, message: e instanceof ProviderError ? e.message : "IMDb GraphQL test failed: " + errMsg(e) });
      }
    }
    if (path === "/ether/view/guide") return routeGuide(req);
    if (path === "/ether/view/detail") return routeDetail(req);
    if (path === "/ether/view/status") return routeStatus();
    if (path === "/ether/job/refresh") return ok(runQueue(JOB_TITLES_PER_RUN));
    if (path === "/ether/action/refresh") {
      if (!isEnabled()) return ok({ toast: { text: "Turn on Show content guide in this plugin’s settings first.", kind: "info" } });
      var ids = titleIds(body.params || {});
      if (!idsUsable(ids)) return ok({ toast: { text: "This title has no usable ID.", kind: "error" } });
      if (!PROVIDERS.some(function (p) { return p.configured(); })) return ok({ toast: { text: "Connect a source in the plugin settings first.", kind: "info" } });
      if (locked(ids)) return ok({ toast: { text: "A refresh is already running.", kind: "info" }, refresh: true });
      var rec = refreshTitle(ids, { previous: readCache(ids) });
      var msg = rec.state === "ok" ? (rec.lastRefreshError ? "Refresh failed; showing the saved guide." : "Content guide updated.") : rec.state === "not_found" ? "No source has this title." : "Sources are unavailable right now.";
      return ok({ toast: { text: msg, kind: rec.state === "ok" && !rec.lastRefreshError ? "success" : "info" }, refresh: true });
    }
    if (path === "/ether/action/runQueue") {
      var res = runQueue(JOB_TITLES_PER_RUN);
      if (res.disabled) return ok({ toast: { text: "Content guide is off; no titles were refreshed.", kind: "info" }, refresh: true });
      return ok({ toast: { text: "Refreshed " + plural(res.refreshed, "title", "titles") + (res.waiting ? "; " + res.waiting + " still waiting for a source" : "") + ".", kind: "success" }, refresh: true });
    }
    if (path === "/ether/action/clearCache") {
      var cleared = clearCache();
      return ok({ toast: { text: "Cleared " + plural(cleared, "entry", "entries") + " and all poster badges.", kind: "success" }, refresh: true });
    }
    return fail("not_found", "Unknown route.", 404);
  } catch (e) {
    plog("error", path + ": " + errMsg(e));
    return fail("upstream_unavailable", "Parents Guide hit an internal error.", 500);
  }
}

globalThis.handle = handle;
// Exposed for tests only; Ether calls handle().
globalThis.__pg = { titleIds: titleIds, cacheKey: cacheKey, mapCategory: mapCategory, parseIMDbGuide: parseIMDbGuide,
  parseTextSeverityGuide: parseTextSeverityGuide, mergeReports: mergeReports, badgeLabels: badgeLabels, guideView: guideView,
  refreshTitle: refreshTitle, readCache: readCache, isStale: isStale, PROVIDERS: PROVIDERS, ProviderError: ProviderError,
  providerFetch: providerFetch, imdb: imdb, CATEGORIES: CATEGORIES };
