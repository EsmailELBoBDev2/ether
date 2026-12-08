import { test } from "node:test";
import { strict as assert } from "node:assert";
import { readFileSync } from "node:fs";
import { createMockHostClient } from "../../../typescript/src/index.ts";
import { createPlugin } from "../plugin.ts";
const folders = JSON.parse(
  readFileSync(new URL("./fixtures/folders.json", import.meta.url), "utf8"),
);
test("scan indexes movies and episodes, manual match survives a new instance, and stale files disappear", async () => {
  const host = createMockHostClient({
    folderRoots: ["/media", "/shows"],
    folders: new Map(Object.entries(folders)),
    catalog: new Map([
      [
        "a",
        {
          id: 1,
          title: "Example Movie",
          type: "movie",
          year: 2001,
          tmdbId: 10,
        },
      ],
      ["b", { id: 2, title: "Example Show", type: "show", tmdbId: 20 }],
    ]),
  });
  let p = createPlugin(host);
  await p.dispatch({ method: "POST", path: "/ether/job/scan" });
  let movie = await p.dispatch({ path: "/stream/movie/tmdb%3A10.json" });
  assert.equal(
    (movie.body as any).streams[0].ether.file,
    "/media/Example Movie (2001)/Example.Movie.2001.1080p.mkv",
  );
  let ep = await p.dispatch({ path: "/stream/series/tmdb%3A20%3A1%3A2.json" });
  assert.equal((ep.body as any).streams[0].ether.file, "/shows/Example Show/Season 1/Example.Show.S01E02.1080p.mkv");
  const page = await p.dispatch({ path: "/ether/view/matches" });
  assert.equal((page.body as any).data.folder0, "/media/Unmatched");
  const match = { root: "/media", folder: "Unmatched", tmdbId: 30, mediaType: "movie" };
  const search = host.catalog.search;
  host.catalog.search = () => { throw new Error("Manual matching must not search the catalogue again"); };
  const save = () => p.dispatch({ method: "POST", path: "/ether/action/match", body: { params: match } });
  assert.deepEqual((await save()).body, { toast: "Match saved.", refresh: true });
  assert.equal((await save()).status, 200);
  assert.deepEqual(((await p.dispatch({ path: "/ether/view/matches" })).body as any).data, {});
  host.catalog.search = search;
  p = createPlugin(host);
  assert.equal(
    ((await p.dispatch({ path: "/stream/movie/tmdb%3A30.json" })).body as any)
      .streams.length,
    1,
  );
  host.state.folderRoots = ["/shows"];
  await p.dispatch({ method: "POST", path: "/ether/job/scan" });
  assert.equal(
    ((await p.dispatch({ path: "/stream/movie/tmdb%3A10.json" })).body as any)
      .streams.length,
    0,
  );
});

test("folders match by provider ID tag, and titles match without punctuation", async () => {
  const dir = (name: string) => ({ name, path: name, dir: true });
  const file = (path: string) => ({
    name: path.split("/").pop(),
    path,
    dir: false,
  });
  const host = createMockHostClient({
    folderRoots: ["/media"],
    folders: new Map<string, unknown[]>([
      [
        "/media",
        [
          dir("The Matrix (1999) {tmdb-603}"),
          dir("Mr. Robot (2015) [imdbid-tt4158110]"),
          dir("Re ZERO (2016)"),
          dir("Wrong Kind (2000) {tmdb-5}"),
        ],
      ],
      [
        "/media/The Matrix (1999) {tmdb-603}",
        [file("The Matrix (1999) {tmdb-603}/The Matrix (1999).mkv")],
      ],
      [
        "/media/Mr. Robot (2015) [imdbid-tt4158110]",
        [file("Mr. Robot (2015) [imdbid-tt4158110]/Mr.Robot.S01E01.mkv")],
      ],
      ["/media/Re ZERO (2016)", [file("Re ZERO (2016)/Re.ZERO.S01E01.mkv")]],
      [
        "/media/Wrong Kind (2000) {tmdb-5}",
        [file("Wrong Kind (2000) {tmdb-5}/Wrong Kind (2000).mkv")],
      ],
    ]) as any,
    catalog: new Map([
      [
        "tmdb:603",
        { id: 1, title: "The Matrix", type: "movie", year: 1999, tmdbId: 603 },
      ],
      [
        "imdb:tt4158110",
        { id: 2, title: "Mr. Robot", type: "show", year: 2015, tmdbId: 62560 },
      ],
      ["tmdb:5", { id: 3, title: "Wrong Kind", type: "show", tmdbId: 5 }],
    ]),
  });
  // Ether's catalogue search is fuzzy; the folder title still has to equal
  // the catalogue title once punctuation is ignored.
  host.catalog.search = () => ({
    titles: [
      { id: 4, title: "Re:ZERO", type: "show", year: 2016, tmdbId: 65942 },
    ],
  });
  const p = createPlugin(host);
  await p.dispatch({ method: "POST", path: "/ether/job/scan" });
  const streams = async (path: string) =>
    ((await p.dispatch({ path })).body as any).streams.length;
  assert.equal(await streams("/stream/movie/tmdb%3A603.json"), 1);
  assert.equal(await streams("/stream/series/tmdb%3A62560%3A1%3A1.json"), 1);
  assert.equal(await streams("/stream/series/tmdb%3A65942%3A1%3A1.json"), 1);
  assert.equal(await streams("/stream/movie/tmdb%3A5.json"), 0);
  const page = await p.dispatch({ path: "/ether/view/matches" });
  assert.equal((page.body as any).data.folder0, "/media/Wrong Kind (2000) {tmdb-5}");
});

test("scheduled scan succeeds when no folder grant is available", async () => {
  const host = createMockHostClient();
  (host.folders as any).roots = () => {
    throw new Error("unknown host method folders.roots");
  };
  const p = createPlugin(host);
  const scan = await p.dispatch({ method: "POST", path: "/ether/job/scan" });
  assert.equal(scan.status, 200);
  assert.deepEqual(scan.body, { ok: true });
  const page = await p.dispatch({ path: "/ether/view/matches" });
  assert.equal((page.body as any).spec.body.at(-1).content, "$t:noFolder");
});

test("matches page bounds long lists and can reach the last folder", async () => {
  const host = createMockHostClient({});
  const unmatched = Array.from({ length: 41 }, (_, i) => ({
    root: "/media",
    name: `Folder ${i + 1}`,
  }));
  host.kv.put("unmatched", JSON.stringify(unmatched));
  const p = createPlugin(host);
  const path = "/ether/view/matches";
  const first = (await p.dispatch({ path })).body as any;
  assert.ok(first.spec.body.length <= 40);
  assert.equal(first.data.folder0, "/media/Folder 1");
  assert.equal(first.spec.body[1].content, "Showing 1 to 18 of 41");
  assert.ok(Buffer.byteLength(JSON.stringify(first)) < 1 << 20);
  const next = first.spec.body.find((block: any) => block.props?.label === "$t:nextPage");
  const nav = (await p.dispatch({
    method: "POST",
    path: "/ether/action/page",
    body: { params: next.props.params },
  })).body as any;
  assert.deepEqual(nav.open, { page: "matches", params: { page: "2" } });
  const second = (await p.dispatch({ path, query: nav.open.params })).body as any;
  assert.equal(second.data.folder0, "/media/Folder 19");
  const last = (await p.dispatch({ path, query: { page: "999" } })).body as any;
  assert.equal(last.data.folder4, "/media/Folder 41");
  assert.equal(last.spec.body[2].props.label, "$t:previousPage");

  host.kv.put("unmatched", JSON.stringify(unmatched.map((folder) => ({
    ...folder,
    root: "/media/" + "長".repeat(30_000),
  }))));
  const longPaths = (await p.dispatch({ path })).body as any;
  assert.equal(Object.keys(longPaths.data).length, 1);
  assert.ok(Buffer.byteLength(JSON.stringify(longPaths)) < 512 * 1024);
});

test("manual matching completes partial NFO coverage for the same title before another scan", async () => {
  const root = "/media";
  const folder = "Unmatched";
  const first = "Unmatched/unknown.mp4";
  const second = "Unmatched/other.mp4";
  const host = createMockHostClient({
    folderRoots: [root],
    folders: new Map(Object.entries({
      ...folders,
      "/media/Unmatched": [
        ...folders["/media/Unmatched"],
        { name: "other.mp4", path: second, dir: false },
        { name: "unknown.nfo", path: "Unmatched/unknown.nfo", dir: false },
      ],
    })),
  });
  host.folders.matchNFO = () => ({ tmdbId: 30, type: "movie" });
  const p = createPlugin(host);
  const coverage = async () => (await p.dispatch({
    method: "POST",
    path: "/ether/source/file-coverage",
    body: { root, paths: [first, second] },
  })).body;
  const streamFiles = async () => {
    const { body } = await p.dispatch({ path: "/stream/movie/tmdb%3A30.json" });
    return (body as any).streams.map((stream: any) => stream.ether.file).sort();
  };

  assert.equal((await p.dispatch({ method: "POST", path: "/ether/job/scan" })).status, 200);
  assert.deepEqual(await coverage(), { covered: [first] });
  assert.deepEqual(await streamFiles(), [root + "/" + first]);
  assert.equal((await p.dispatch({
    method: "POST",
    path: "/ether/action/match",
    body: { root, folder, tmdbId: 30, mediaType: "movie" },
  })).status, 200);

  host.folders.roots = host.folders.list = () => {
    throw new Error("Folder enumeration is restricted to non-client routes");
  };
  assert.deepEqual(await coverage(), { covered: [first, second] });
  assert.deepEqual(await streamFiles(), [root + "/" + second, root + "/" + first]);
});
