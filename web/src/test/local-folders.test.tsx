import { fireEvent, screen, within } from "@testing-library/react";
import { beforeAll, describe, expect, it } from "vitest";
import { calls, renderApp, settleUi } from "./harness";

const wait = { timeout: 15000 };

beforeAll(async () => {
  await Promise.all([
    import("../pages/libraries/Libraries"),
    import("../pages/libraries/LibraryPage"),
  ]);
});

describe("Local folders console UI", () => {
  it("creates a library with TMDB and folders chosen in the same drawer", async () => {
    const { fake } = renderApp("/libraries", { latencyMs: 15 });
    fireEvent.click(await screen.findByRole("button", { name: "New library" }, wait));
    const picker = within(await screen.findByRole("dialog", { name: "New library" }));
    fireEvent.click(await picker.findByRole("button", { name: "TMDB Movies" }));
    for (const path of ["/srv/media/Movies", "D:\\Media\\4K", "\\\\nas\\share\\Series"]) {
      fireEvent.click(await picker.findByRole("button", { name: "Folder on this server" }));
      await picker.findByRole("list", { name: "Subfolders" }, wait);
      fireEvent.change(picker.getByRole("textbox", { name: "Go to folder path" }), {
        target: { value: path },
      });
      fireEvent.click(picker.getByRole("button", { name: "Add folder" }));
      expect(await picker.findByRole("button", { name: path })).toHaveAttribute(
        "aria-current",
        "true",
      );
    }
    fireEvent.click(picker.getByRole("button", { name: "Continue" }));
    fireEvent.click(picker.getByRole("button", { name: /Everything from this source/ }));
    fireEvent.change(await screen.findByLabelText("Library name"), {
      target: { value: "Family Media" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Create library" }));
    expect(
      await screen.findByRole("heading", { name: "Family Media", level: 1 }, wait),
    ).toBeVisible();
    expect(
      calls(fake, "POST", "/libraries").find((call) => call.path === "/libraries")?.body,
    ).toMatchObject({
      sources: ["tmdb-movies"],
      folderPaths: ["/srv/media/Movies", "D:\\Media\\4K", "\\\\nas\\share\\Series"],
    });
  });

  it("defaults folder-only libraries to Movies & TV shows and saves mixed mediaType", async () => {
    const { fake } = renderApp("/libraries", { latencyMs: 15 });
    fireEvent.click(await screen.findByRole("button", { name: "New library" }, wait));
    const picker = within(await screen.findByRole("dialog", { name: "New library" }));
    fireEvent.click(await picker.findByRole("button", { name: "Folder on this server" }));
    await picker.findByRole("list", { name: "Subfolders" }, wait);
    fireEvent.change(picker.getByRole("textbox", { name: "Go to folder path" }), {
      target: { value: "/srv/media/Mixed" },
    });
    fireEvent.click(picker.getByRole("button", { name: "Add folder" }));
    fireEvent.click(picker.getByRole("button", { name: "Continue" }));
    fireEvent.click(picker.getByRole("button", { name: /Everything from this source/ }));
    expect(await screen.findByRole("radio", { name: "Movies & TV shows" })).toBeChecked();
    fireEvent.change(await screen.findByLabelText("Library name"), {
      target: { value: "Mixed Vault" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Create library" }));
    expect(
      await screen.findByRole("heading", { name: "Mixed Vault", level: 1 }, wait),
    ).toBeVisible();
    expect(
      calls(fake, "POST", "/libraries").find((call) => call.path === "/libraries")?.body,
    ).toMatchObject({
      mediaType: "",
      folderPaths: ["/srv/media/Mixed"],
    });
  });

  it("renders online and offline folders in one list and handles rescan, change, and safe remove confirmation", async () => {
    const { fake } = renderApp("/libraries/1/settings");

    expect(await screen.findByRole("heading", { name: "Movies", level: 1 }, wait)).toBeVisible();

    const list = await screen.findByRole("list", { name: "Library sources" }, wait);
    await within(list).findByText("/mnt/usb-drive/Archive", {}, wait);
    const rows = within(list).getAllByRole("listitem").slice(1);
    expect(rows).toHaveLength(2);

    // Online row
    expect(rows[0]).toHaveTextContent("/srv/media/Movies");
    expect(rows[0]).toHaveTextContent("Online");
    expect(rows[0]).toHaveTextContent("3 files not matched");
    expect(rows[0]).toHaveTextContent("1 unreadable file");

    // Offline row with plain reason
    expect(rows[1]).toHaveTextContent("/mnt/usb-drive/Archive");
    expect(rows[1]).toHaveTextContent("Offline");
    expect(within(rows[1]!).getByText("Offline")).toHaveAttribute(
      "title",
      "Folder is empty — was a drive unplugged?",
    );

    // Rescan online folder
    fireEvent.click(within(rows[0]!).getByRole("button", { name: "Rescan" }));
    await settleUi(() => {
      expect(calls(fake, "POST", "/local-folders/roots/101/rescan")).toHaveLength(1);
    });

    // Change offline folder path
    fireEvent.click(within(rows[1]!).getByRole("button", { name: "More actions" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Change folder" }));
    const editDrawer = await screen.findByRole("dialog", { name: "Change folder" });
    const editPath = within(editDrawer).getByRole("textbox", { name: "Go to folder path" });
    await settleUi(() => {
      expect(editPath).toHaveValue("/mnt/usb-drive/Archive");
    });
    fireEvent.change(editPath, { target: { value: "/srv/media/4K Archive" } });
    fireEvent.click(within(editDrawer).getByRole("button", { name: "Save folder" }));

    await settleUi(() => {
      expect(calls(fake, "POST", "/local-folders/roots/102/edit").at(-1)?.body).toEqual({
        path: "/srv/media/4K Archive",
      });
      expect(screen.getByRole("list", { name: "Library sources" })).toHaveTextContent(
        "/srv/media/4K Archive",
      );
    });

    // Remove folder shows confirmation stating files on disk are never touched
    const updatedRows = within(screen.getByRole("list", { name: "Library sources" })).getAllByRole(
      "listitem",
    );
    fireEvent.click(within(updatedRows[2]!).getByRole("button", { name: "More actions" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Remove" }));

    expect(await screen.findByText(/Stop using.*4K Archive/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Remove folder", hidden: true }));

    await settleUi(() => {
      expect(calls(fake, "POST", "/local-folders/roots/102/remove")).toHaveLength(1);
      expect(
        within(screen.getByRole("list", { name: "Library sources" })).getAllByRole("listitem"),
      ).toHaveLength(2);
    });
  });

  it("resolves Needs a look files via one-click poster guess, catalogue search, home video, and episode coordinates", async () => {
    const { fake } = renderApp("/libraries/1/settings");
    fireEvent.click(await screen.findByRole("button", { name: "3 files not matched" }, wait));

    const queue = await screen.findByRole("list", { name: "Unmatched files" }, wait);
    let items = within(queue).getAllByRole("listitem");
    expect(items).toHaveLength(4);

    // First item: Solaris.mkv — click the 1972 Solaris candidate poster card
    expect(items[0]).toHaveTextContent("Solaris.mkv");
    expect(items[0]).toHaveTextContent("/srv/media/Movies/Sci-Fi");
    const solaris1972 = within(items[0]!).getAllByRole("button", { name: /Solaris/ })[0]!;
    fireEvent.click(solaris1972);

    await settleUi(() => {
      expect(calls(fake, "POST", "/local-folders/needs-look/501").at(-1)?.body).toMatchObject({
        kind: "movie",
        candidate: { tmdb: 593, title: "Solaris", year: 1972, kind: "movie" },
      });
      expect(
        within(screen.getByRole("list", { name: "Unmatched files" })).getAllByRole("listitem"),
      ).toHaveLength(3);
    });

    // Second item: use "Search for it" with reused TitleSearch
    items = within(screen.getByRole("list", { name: "Unmatched files" })).getAllByRole("listitem");
    fireEvent.click(within(items[0]!).getByRole("button", { name: "Search for it" }));
    const searchInput = await within(items[0]!).findByPlaceholderText(
      "Search movies and TV shows…",
    );
    fireEvent.change(searchInput, { target: { value: "the" } });
    const resultsList = await within(items[0]!).findByRole(
      "list",
      { name: "Search results" },
      wait,
    );
    const firstResult = within(resultsList).getAllByRole("button")[0]!;
    fireEvent.click(firstResult);

    await settleUi(() => {
      expect(calls(fake, "POST", "/local-folders/needs-look/502")).toHaveLength(1);
      expect(
        within(screen.getByRole("list", { name: "Unmatched files" })).getAllByRole("listitem"),
      ).toHaveLength(2);
    });

    // Third item: mark as "It's a home video"
    items = within(screen.getByRole("list", { name: "Unmatched files" })).getAllByRole("listitem");
    fireEvent.click(within(items[0]!).getByRole("button", { name: "It's a home video" }));

    await settleUi(() => {
      expect(calls(fake, "POST", "/local-folders/needs-look/503").at(-1)?.body).toEqual({
        kind: "personal",
      });
      expect(
        within(screen.getByRole("list", { name: "Unmatched files" })).getAllByRole("listitem"),
      ).toHaveLength(1);
    });

    // Fourth item: no episode numbers in the name, so the server asks for them
    items = within(screen.getByRole("list", { name: "Unmatched files" })).getAllByRole("listitem");
    expect(items[0]).toHaveTextContent("The.Office.Pilot.mkv");
    fireEvent.click(within(items[0]!).getAllByRole("button", { name: /The Office/ })[0]!);
    const season = await within(items[0]!).findByLabelText("Season", {}, wait);
    expect(calls(fake, "POST", "/local-folders/needs-look/504")).toHaveLength(1);
    fireEvent.change(season, { target: { value: "1" } });
    fireEvent.change(within(items[0]!).getByLabelText("Episodes"), { target: { value: "1, 2" } });
    fireEvent.click(within(items[0]!).getAllByRole("button", { name: /The Office/ })[0]!);

    await settleUi(() => {
      expect(calls(fake, "POST", "/local-folders/needs-look/504").at(-1)?.body).toMatchObject({
        kind: "episode",
        season: 1,
        episodes: [1, 2],
      });
    });

    expect(await screen.findByText("All files matched")).toBeVisible();
  });

  it("supports ignoring a file in Needs a look", async () => {
    const { fake } = renderApp("/libraries/1/settings");
    fireEvent.click(await screen.findByRole("button", { name: "3 files not matched" }, wait));

    const queue = await screen.findByRole("list", { name: "Unmatched files" }, wait);
    const first = within(queue).getAllByRole("listitem")[0]!;
    fireEvent.click(within(first).getByRole("button", { name: "Ignore" }));

    await settleUi(() => {
      expect(calls(fake, "POST", "/local-folders/needs-look/501").at(-1)?.body).toEqual({
        kind: "ignored",
      });
    });
  });

  it("browses Home videos by folder in a single list with breadcrumbs", async () => {
    renderApp("/libraries/1");
    fireEvent.click(await screen.findByRole("button", { name: "Home videos" }, wait));

    const list = await screen.findByRole("list", { name: "Home videos" }, wait);
    expect(within(list).getByRole("button", { name: /2025 Summer Trip/ })).toBeVisible();
    expect(within(list).getByRole("button", { name: /Birthdays/ })).toBeVisible();
    expect(within(list).getByText("First Snow in the Backyard")).toBeVisible();

    // Drill into "2025 Summer Trip" -> "Hikes"
    fireEvent.click(within(list).getByRole("button", { name: /2025 Summer Trip/ }));
    expect(await screen.findByText("Lake Cabin Weekend")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: /Hikes/ }));
    expect(await screen.findByText("Ridge Trail")).toBeVisible();

    // Navigate back to root via breadcrumb
    const crumbs = screen.getByRole("navigation", { name: "Home video folders" });
    fireEvent.click(within(crumbs).getByRole("button", { name: "Home videos" }));
    expect(await screen.findByText("First Snow in the Backyard")).toBeVisible();
  });

  it("simplifies Local folders library settings and removes plugin-era Local folders UI", async () => {
    const { fake } = renderApp("/libraries/1/settings");

    const tplRes = await fake.fetch("http://localhost/ether/api/plugins/studio/templates");
    const tplJson = (await tplRes.json()) as { templates: { id: string }[] };
    expect((tplJson.templates ?? []).some((tpl) => tpl.id === "local_files")).toBe(false);

    const mpRes = await fake.fetch("http://localhost/ether/api/plugins/marketplace");
    const mpJson = (await mpRes.json()) as { entries: { id: string }[] };
    expect((mpJson.entries ?? []).some((p) => p.id === "community.local.folders")).toBe(false);

    expect(await screen.findByRole("heading", { name: "Movies", level: 1 }, wait)).toBeVisible();
    expect(await screen.findByRole("button", { name: "Delete" }, wait)).toBeVisible();
    expect(screen.getByRole("heading", { name: "Titles come from" })).toBeInTheDocument();
    expect(screen.getAllByRole("tab").map((tab) => tab.textContent)).toEqual([
      "Browse",
      "Rules",
      "Tabs",
      "Settings",
    ]);
  });
});
