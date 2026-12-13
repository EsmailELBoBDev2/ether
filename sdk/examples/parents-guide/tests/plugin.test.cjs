// Run: deno run -A --no-config tests/plugin.test.cjs
// The plugin runs in a node:vm context with a mocked `ether` global.
'use strict';
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const assert = require('node:assert/strict');
const { validate, unresolvedRefs } = require('./viewspec-check.cjs');
const plain = (o) => (o === undefined ? o : JSON.parse(JSON.stringify(o)));
const deq = (a, b, m) => assert.deepEqual(plain(a), plain(b), m || JSON.stringify(plain(a)));

const ROOT = path.resolve(__dirname, '..');
const SOURCE = fs.readFileSync(path.join(ROOT, 'src/plugin.js'), 'utf8');
const fx = (n) => JSON.parse(fs.readFileSync(path.join(__dirname, 'fixtures', n + '.json'), 'utf8'));
let passed = 0;
const results = [];
function test(name, fn) {
  try { fn(); passed++; results.push('ok   ' + name); }
  catch (e) { results.push('FAIL ' + name + '\n     ' + (e && e.stack || e).toString().split('\n').slice(0, 4).join('\n     ')); }
}

function makePlugin({ routes = {}, settings = {}, clock } = {}) {
  const kv = new Map(), calls = [], badgeCalls = [], logs = [];
  let t = clock || Date.UTC(2026, 11, 12, 12, 0, 0);
  class FakeDate extends Date { static now() { return t; } }
  const ether = {
    log: (...a) => logs.push(a.join(' ')),
    settings: { get: () => ({ enabled: true, refreshDays: '30', badgeMinimum: 'moderate', requestsPerMinute: '40', ...settings }) },
    kv: {
      get: (k) => (kv.has(k) ? kv.get(k) : null),
      put: (k, v) => { assert.equal(typeof v, 'string'); kv.set(k, v); },
      delete: (k) => { kv.delete(k); },
      list: (p) => [...kv.keys()].filter((k) => k.startsWith(p || '')).sort(),
    },
    badges: {
      set: (setKey, entries) => {
        assert.equal(setKey, 'content');
        for (const e of entries) {
          assert.ok(e.title.type === 'movie' || e.title.type === 'show');
          assert.ok(e.title.tmdb || e.title.imdb);
          assert.ok(e.labels.length <= 3);
          for (const label of e.labels) assert.match(label, /^[A-Z0-9 +&'./-]{1,16}$/);
        }
        badgeCalls.push(JSON.parse(JSON.stringify(entries)));
        return { titles: entries.length };
      },
      clear: () => { badgeCalls.push('clear'); },
      usage: () => ({ titles: 3, quotaTitles: 200000 }),
    },
    http: {
      fetch: (req) => {
        calls.push(req);
        if (req.url.includes('commonsensemedia.org')) return routes.csm ? routes.csm(req) : { status: 404, body: '' };
        assert.equal(req.url, 'https://api.graphql.imdb.com/');
        assert.equal(req.method, 'POST');
        assert.equal(req.timeoutMs, 30000);
        deq(req.headers, {
          'User-Agent': 'Mozilla/5.0', 'Content-Type': 'application/json', Accept: 'application/json',
          Origin: 'https://www.imdb.com', Referer: 'https://www.imdb.com/', 'x-imdb-client-name': 'imdb-web-next',
        }, 'IMDb GraphQL request headers must match the working example');
        const requestBody = JSON.parse(req.body);
        assert.match(requestBody.query, /parentsGuide/);
        assert.match(requestBody.query, /guideItems\(first: 100\)/);
        for (const [fragment, handler] of Object.entries(routes)) if (req.url.includes(fragment)) return handler(req);
        return { status: 404, body: '{"errors":[{"message":"fixture not found"}]}' };
      },
    },
  };
  const ctx = vm.createContext({ ether, Date: FakeDate, JSON, Math, Object, Array, String, Number, Error, RegExp, encodeURIComponent, isFinite });
  vm.runInContext(SOURCE, ctx, { filename: 'plugin.js' });
  return {
    handle: (r) => ctx.handle(JSON.parse(JSON.stringify(r))), pg: ctx.__pg, kv, calls, badgeCalls, logs,
    advance: (ms) => { t += ms; },
  };
}
const json = (o, status = 200, headers) => () => ({ status, body: JSON.stringify(o), headers });
const imdbAll = { 'graphql.imdb.com': json(fx('imdb_guide_all')) };
const movieQ = { recordType: 'title', type: 'movie', tmdbId: '550', imdbId: 'tt0137523', titleKey: '1000000550' };
const view = (p, q) => p.handle({ method: 'GET', path: '/ether/view/guide', query: q });
const checkView = (res) => {
  assert.equal(res.status, 200);
  assert.ok(Array.isArray(res.body.spec.header) && res.body.spec.header.length > 0);
  const errs = validate(res.body.spec);
  deq(errs, [], 'ViewSpec errors:\n' + errs.join('\n'));
  deq(unresolvedRefs(res.body.spec, res.body.data), [], 'unresolved field references');
  assert.ok(JSON.stringify(res.body).length < 1 << 20);
  return res.body;
};
const cat = (rec, id) => rec.categories.find((c) => c.id === id);

test('IMDb GraphQL returns all guide categories and uses the required headers', () => {
  const p = makePlugin({ routes: imdbAll });
  const body = checkView(view(p, movieQ));
  const rec = p.pg.readCache(p.pg.titleIds(movieQ));
  assert.equal(rec.state, 'ok');
  deq(rec.categories.map((c) => c.id), ['sex', 'violence', 'profanity', 'substances', 'frightening']);
  for (const c of rec.categories) assert.equal(c.coverage, 'complete', c.id);
  assert.equal(cat(rec, 'violence').sources[0].original, 'Severe');
  assert.equal(cat(rec, 'violence').estimate, 'severe');
  assert.equal(cat(rec, 'substances').estimate, 'mild');
  assert.equal(rec.other.length, 1);
  assert.equal(rec.other[0].items[0].text, 'Strobe effects in a nightclub scene.');
  assert.match(body.data.sources, /IMDb Parents Guide \(imdb\.com\)/);
  assert.match(body.data.sources, /Updated just now/);
  assert.equal(body.detail.key, 'parents-guide');
  assert.equal(body.detail.categories.find((c) => c.key === 'violence').items.length, 1);
  assert.match(JSON.parse(p.calls[0].body).query, /title\(id: "tt0137523"\)/);
});

test('Common Sense Media fallback uses the curl-compatible request and shared severity bands', () => {
  const html = 'csm_review_rating_details_sex:2,csm_review_rating_details_violence:4,csm_review_rating_details_language:3,csm_review_rating_details_drugs:2<h2>Sex, Romance &amp; Nudity</h2><p>A sexual reference.</p><h2>Violence &amp; Scariness</h2><p>Prison violence.</p><h2>Language</h2><p>Frequent profanity.</p><h2>Drinking, Drugs &amp; Smoking</h2><p>Smoking is shown.</p>';
  const p = makePlugin({ routes: { 'graphql.imdb.com': json({}, 503), csm: (req) => { assert.equal(req.method, 'GET'); assert.equal(req.url, 'https://www.commonsensemedia.org/movie-reviews/the-shawshank-redemption'); assert.equal(req.headers['Accept'], 'text/html,application/xhtml+xml'); assert.match(req.headers['User-Agent'], /Chrome\/131/); return { status: 200, body: html }; } } });
  const q = { type: 'movie', tmdbId: '278', imdbId: 'tt0111161', title: 'The Shawshank Redemption' };
  checkView(view(p, q));
  const rec = p.pg.readCache(p.pg.titleIds(q));
  assert.equal(rec.state, 'ok');
  assert.equal(cat(rec, 'violence').estimate, 'severe');
  assert.equal(cat(rec, 'sex').estimate, 'moderate');
});

test('categories absent from IMDb remain Unknown, never None', () => {
  const p = makePlugin({ routes: { 'graphql.imdb.com': json(fx('imdb_guide_partial')) } });
  const q = { type: 'movie', tmdbId: '551', imdbId: 'tt0000551' };
  const body = checkView(view(p, q));
  const rec = p.pg.readCache(p.pg.titleIds(q));
  assert.equal(cat(rec, 'violence').coverage, 'complete');
  assert.equal(cat(rec, 'profanity').coverage, 'partial');
  assert.equal(cat(rec, 'profanity').sources[0].original, 'Moderate');
  for (const id of ['sex', 'substances', 'frightening']) {
    assert.equal(cat(rec, id).coverage, 'missing');
    assert.equal(cat(rec, id).estimate, null);
    assert.equal(cat(rec, id).explicitNone, false);
  }
  assert.equal(body.data.cats.find((c) => c.key === 'sex').band, 'Unknown');
});

test('explicit IMDb None severity is preserved', () => {
  const p = makePlugin();
  const rep = p.pg.parseTextSeverityGuide('fixture', 'Fixture', 'Fixture data', fx('textsev_none_spoilers'));
  const rec = p.pg.mergeReports(p.pg.titleIds({ type: 'movie', tmdbId: '10', imdbId: 'tt0000010' }), [rep], []);
  rec.state = 'ok';
  assert.equal(cat(rec, 'sex').explicitNone, true);
  assert.equal(cat(rec, 'sex').estimate, 'none');
  assert.equal(cat(rec, 'sex').coverage, 'complete');
});

test('severe content produces compact poster badges', () => {
  const p = makePlugin({ routes: imdbAll, settings: { posterBadges: true } });
  view(p, movieQ);
  const [entry] = p.badgeCalls[0];
  deq(entry.title, { type: 'movie', tmdb: 550, imdb: 'tt0137523' });
  deq(entry.labels, ['SEVERE VIOLENCE', 'SEVERE PROFANITY', 'MOD. SEX']);
  const rec = p.pg.readCache(p.pg.titleIds(movieQ));
  deq(p.pg.badgeLabels(rec, 'severe'), ['SEVERE VIOLENCE', 'SEVERE PROFANITY']);
  deq(p.pg.badgeLabels(rec, 'off'), []);
  const before = p.calls.length;
  view(p, movieQ);
  assert.equal(p.calls.length, before, 'cached title view does not refetch IMDb');
});

test('show descriptions are bounded by the GraphQL first:100 request', () => {
  const edges = Array.from({ length: 100 }, (_, i) => ({ node: { isSpoiler: false, text: { plainText: `Violence description ${i + 1}.` } } }));
  const payload = { data: { title: { id: 'tt0944947', titleText: { text: 'Long Series' }, parentsGuide: { categories: [
    { category: { text: 'Violence & Gore' }, severity: { text: 'Severe' }, guideItems: { edges } },
  ] } } } };
  const p = makePlugin({ routes: { 'graphql.imdb.com': json(payload) } });
  const q = { type: 'show', tmdbId: '1399', imdbId: 'tt0944947' };
  checkView(view(p, q));
  const rec = p.pg.readCache(p.pg.titleIds(q));
  assert.equal(cat(rec, 'violence').items.length, 100);
  assert.equal(cat(rec, 'violence').coverage, 'complete');
  assert.ok(p.calls[0].body.includes('guideItems(first: 100)'));
});

test('spoiler descriptions remain hidden behind their reveal control', () => {
  const p = makePlugin();
  const rep = p.pg.parseTextSeverityGuide('fixture', 'Fixture', 'Fixture data', fx('textsev_none_spoilers'));
  const rec = p.pg.mergeReports(p.pg.titleIds({ type: 'movie', tmdbId: '10', imdbId: 'tt0000010' }), [rep], []);
  rec.state = 'ok';
  const v = p.pg.guideView(rec, { pg: 'frightening' });
  deq(validate(v.spec), []);
  assert.equal(v.data.current.shown.length, 1);
  assert.equal(v.data.current.hidden.length, 1);
  assert.ok(!JSON.stringify(v.data.current.shown).includes('mother dies'));
  assert.ok(v.spec.body.find((b) => b.frame === 'ether.tabs').blocks.some((b) => b.frame === 'ether.drawer'));
});

for (const status of [401, 403]) test(`IMDb rejects the request with HTTP ${status}`, () => {
  const p = makePlugin({ routes: { 'graphql.imdb.com': json({ error: 'request denied' }, status) } });
  const body = checkView(view(p, movieQ));
  assert.match(body.data.message, new RegExp(`refused the request \\(HTTP ${status}\\)`));
  assert.equal(p.calls.length, 1, 'authorization failures are not retried');
  const state = JSON.parse(p.kv.get('p:imdb'));
  assert.equal(state.lastCode, 'auth');
  assert.ok(state.backoffUntil - Date.UTC(2026, 11, 12, 12) >= 6 * 3600000 - 1);
});

test('malformed JSON, GraphQL errors, and missing titles are handled', () => {
  const malformed = makePlugin({ routes: { 'graphql.imdb.com': () => ({ status: 200, body: '{' }) } });
  assert.match(checkView(view(malformed, movieQ)).data.message, /malformed JSON/);
  const gqlError = makePlugin({ routes: { 'graphql.imdb.com': json({ errors: [{ message: 'Parents Guide unavailable' }] }) } });
  assert.match(checkView(view(gqlError, movieQ)).data.message, /IMDb GraphQL error/);
  const missing = makePlugin({ routes: { 'graphql.imdb.com': json({ data: { title: null } }) } });
  assert.match(checkView(view(missing, movieQ)).data.message, /no content guide for this title/);
});

test('timeouts retry once, then back off; 429 honors Retry-After', () => {
  let n = 0;
  const p = makePlugin({ routes: { 'graphql.imdb.com': () => { n++; throw new Error('http.fetch: context deadline exceeded (timeout)'); } } });
  assert.match(checkView(view(p, movieQ)).data.message, /did not answer \(timed out\)/);
  assert.equal(n, 2);
  assert.equal(JSON.parse(p.kv.get('p:imdb')).lastCode, 'timeout');
  const p2 = makePlugin({ routes: { 'graphql.imdb.com': json({}, 429, { 'retry-after': '90' }) } });
  view(p2, movieQ);
  assert.equal(JSON.parse(p2.kv.get('p:imdb')).backoffUntil - Date.UTC(2026, 11, 12, 12), 90000);
});

test('duplicate descriptions merge, spoilers win, and source conflicts stay visible', () => {
  const p = makePlugin({ routes: imdbAll });
  view(p, movieQ);
  const rec = p.pg.readCache(p.pg.titleIds(movieQ));
  assert.equal(cat(rec, 'violence').items.length, 1);
  assert.equal(cat(rec, 'violence').items[0].duplicates, 1);
  const other = p.pg.parseTextSeverityGuide('fixture', 'Fixture', 'Fixture data', {
    title: 'Fixture', categories: [
      { name: 'Violence & Gore', severity: 'Moderate', items: [{ text: 'A fight ends with blood on the pavement.', spoiler: true }] },
      { name: 'Sex & Nudity', severity: 'None', items: [] },
    ],
  });
  const imdbReport = p.pg.parseIMDbGuide(fx('imdb_guide_all'), p.pg.titleIds(movieQ));
  const merged = p.pg.mergeReports(p.pg.titleIds(movieQ), [imdbReport, other], []);
  const violence = cat(merged, 'violence');
  deq(violence.items[0].providers, ['imdb', 'fixture']);
  assert.equal(violence.items[0].spoiler, true);
  assert.equal(violence.conflict, true);
  deq(violence.sources.map((s) => s.original), ['Severe', 'Moderate']);
  assert.equal(cat(merged, 'sex').conflict, true);
});

test('cached guides refresh in the background and negative results are cached', () => {
  const p = makePlugin({ routes: imdbAll });
  view(p, movieQ);
  assert.equal(p.calls.length, 1);
  for (let i = 0; i < 5; i++) view(p, movieQ);
  assert.equal(p.calls.length, 1);
  p.advance(31 * 86400000);
  const stale = checkView(view(p, movieQ));
  assert.equal(p.calls.length, 1);
  assert.match(stale.data.sources, /Updated 31 days ago/);
  assert.ok(p.kv.has('q:movie:tmdb:550'));
  const job = p.handle({ method: 'POST', path: '/ether/job/refresh', body: {} });
  deq(job.body, { refreshed: 1, waiting: 0 });
  assert.equal(p.calls.length, 2);
  assert.ok(!p.kv.has('q:movie:tmdb:550'));
  const changed = p.pg.titleIds({ ...movieQ, imdbId: 'tt9999999' });
  assert.equal(p.pg.readCache(changed), null);
  const nf = makePlugin({ routes: { 'graphql.imdb.com': json({ data: { title: null } }) } });
  view(nf, movieQ);
  view(nf, movieQ);
  assert.equal(nf.calls.length, 1, 'not-found result is cached');
});

test('local request budget limits one IMDb call per title', () => {
  const p = makePlugin({ routes: imdbAll, settings: { requestsPerMinute: '10' } });
  for (let i = 0; i < 8; i++) view(p, { type: 'movie', tmdbId: String(600 + i), imdbId: `tt0000${600 + i}` });
  assert.equal(p.calls.length, 8);
  assert.ok(p.kv.has('p:imdb'));
});

test('every detail state and the status page returns a valid ViewSpec', () => {
  const p = makePlugin({ routes: imdbAll });
  for (const pg of ['summary', 'sex', 'violence', 'profanity', 'substances', 'frightening', 'other', 'bogus']) checkView(view(p, { ...movieQ, pg }));
  assert.match(checkView(view(p, { type: 'movie', tmdbId: '550' })).data.message, /no IMDb ID/);
  const status = checkView(p.handle({ method: 'GET', path: '/ether/view/status', query: {} }));
  assert.equal(status.title, '$t:status_page');
});

test('health and connection test call IMDb GraphQL with the same query headers', () => {
  const p = makePlugin({ routes: imdbAll });
  deq(p.handle({ method: 'GET', path: '/ether/health' }).body, { status: 'ok', reason: '' });
  const result = p.handle({ method: 'POST', path: '/ether/test', body: {} });
  assert.equal(result.body.ok, true);
  assert.match(result.body.message, /IMDb GraphQL answered/);
  assert.match(JSON.parse(p.calls[0].body).query, /title\(id: "tt0111161"\)/);
});

test('plugin is off by default and disabled views make no IMDb calls', () => {
  const p = makePlugin({ settings: { enabled: false }, routes: imdbAll });
  assert.match(checkView(view(p, movieQ)).data.message, /content guide is off/i);
  assert.equal(p.calls.length, 0);
  assert.equal(p.badgeCalls.at(-1), 'clear');
  deq(p.handle({ method: 'GET', path: '/ether/job/refresh', query: {} }).body, { refreshed: 0, waiting: 0, disabled: true });
});

test('manifest declares IMDb and Common Sense Media without an API key', () => {
  const m = JSON.parse(fs.readFileSync(path.join(ROOT, 'manifest.json'), 'utf8'));
  assert.equal(m.ether.runtime.entry, 'dist/plugin.js');
  assert.equal(m.version, '0.2.3');
  assert.equal(m.ether.contributes.slots.some((s) => s.slot === 'title.detail'), true);
  assert.equal(fs.readFileSync(path.join(ROOT, 'dist/plugin.js'), 'utf8'), SOURCE);
  deq(m.ether.permissions.network, ['api.graphql.imdb.com', 'www.commonsensemedia.org', 'kids-in-mind.com']);
  assert.equal(m.ether.permissions.secrets, undefined);
  assert.match(SOURCE, /"x-imdb-client-name": "imdb-web-next"/);
  const schema = JSON.parse(fs.readFileSync(path.join(ROOT, 'settings.schema.json'), 'utf8'));
  assert.equal(schema.fields.find((f) => f.key === 'enabled').default, false);
  const strings = JSON.parse(fs.readFileSync(path.join(ROOT, 'i18n/en.json'), 'utf8'));
  const refs = [...JSON.stringify(m).matchAll(/\$t:([a-z0-9_]+)/g), ...fs.readFileSync(path.join(ROOT, 'settings.schema.json'), 'utf8').matchAll(/\$t:([a-z0-9_]+)/g)].map((x) => x[1]);
  for (const key of refs) assert.ok(strings[key], 'missing string ' + key);
  assert.ok(!/mediableach/i.test(SOURCE + JSON.stringify(m) + JSON.stringify(schema) + JSON.stringify(strings)));
});

console.log(results.join('\n'));
console.log(`\n${passed}/${results.length} passed`);
if (passed !== results.length) process.exit(1);
