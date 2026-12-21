import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ApiError } from "../lib/api";
import { mediuxApi, parseSetFilter } from "../lib/mediux";
import { calls } from "./harness";
import { renderAppWith } from "./routes";

const WAIT = { timeout: 4000 };

async function openTitleArtwork() {
  const rendered = renderAppWith("/metadata/artwork", () => undefined);
  fireEvent.click(await screen.findByRole("button", { name: "Poster studio actions" }, WAIT));
  fireEvent.click(await screen.findByRole("menuitem", { name: "Title artwork…" }, WAIT));
  const drawer = await screen.findByRole("dialog", { name: "Title artwork" });
  return { ...rendered, drawer };
}

describe("MediUX sets in the Title artwork drawer", () => {
  it("previews a set, applies the chosen images and restores the set", async () => {
    const { fake, drawer } = await openTitleArtwork();
    expect(within(drawer).getByRole("tab", { name: "MediUX Sets" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    for (const tab of ["TMDB", "Plugins", "Upload"])
      expect(within(drawer).getByRole("tab", { name: tab })).toBeInTheDocument();

    fireEvent.click(await within(drawer).findByRole("button", { name: /by RedHeadJedi/ }, WAIT));
    const poster = await within(drawer).findByRole("checkbox", { name: "Poster" }, WAIT);
    expect(poster).toBeChecked();
    expect(within(drawer).getByRole("checkbox", { name: "ClearLogo" })).not.toBeChecked();
    fireEvent.click(within(drawer).getByRole("checkbox", { name: "Backdrop" }));
    expect(within(drawer).getByRole("switch", { name: /Skip title\/logo overlays/ })).toBeChecked();

    fireEvent.click(within(drawer).getByRole("button", { name: "Apply set" }));
    await waitFor(() => expect(calls(fake, "POST", "/artwork/mediux/apply")).toHaveLength(1));
    const apply = calls(fake, "POST", "/artwork/mediux/apply")[0]!.body as {
      assetIds: string[];
      skipTitleOverlays: boolean;
    };
    expect(apply.skipTitleOverlays).toBe(true);
    expect(apply.assetIds).toContain("18492:poster");
    expect(apply.assetIds).not.toContain("18492:backdrop");
    expect(apply.assetIds).not.toContain("18492:logo");

    await within(drawer).findByText("Applied · Auto-sync", {}, WAIT);
    fireEvent.click(within(drawer).getByRole("button", { name: "Revert set" }));
    await waitFor(() =>
      expect(calls(fake, "POST", "/artwork/mediux/applications/app1/revert").at(-1)?.body).toEqual({
        assetIds: [],
      }),
    );
  });

  it("asks which kind of set a bare ID is before previewing an import", async () => {
    const { fake, drawer } = await openTitleArtwork();
    fireEvent.click(within(drawer).getByRole("button", { name: "Import URL / YAML" }));
    fireEvent.change(within(drawer).getByLabelText("MediUX link, set ID, boxset ID or YAML"), {
      target: { value: "55555" },
    });
    fireEvent.click(within(drawer).getByRole("button", { name: "Preview set" }));
    fireEvent.click(await within(drawer).findByRole("button", { name: "Collection set" }, WAIT));
    await waitFor(() =>
      expect(calls(fake, "POST", "/artwork/mediux/preview").at(-1)?.body).toMatchObject({
        input: "55555",
        setType: "collection",
      }),
    );
    expect(await within(drawer).findByRole("button", { name: "Apply set" }, WAIT)).toBeEnabled();
  });

  it("marks the title logo Auto-skipped only when the server reports it", async () => {
    const { drawer } = await openTitleArtwork();
    fireEvent.click(await within(drawer).findByRole("button", { name: /by RedHeadJedi/ }, WAIT));
    await within(drawer).findByRole("checkbox", { name: "Poster" }, WAIT);
    expect(screen.queryByText("Auto-skipped")).toBeNull();
    fireEvent.click(within(drawer).getByRole("button", { name: "Apply set" }));
    await within(drawer).findByText("Applied · Auto-sync", {}, WAIT);
    fireEvent.click(within(drawer).getByRole("button", { name: "Close" }));
    fireEvent.click(await screen.findByRole("tab", { name: /Layers/ }, WAIT));
    expect((await screen.findAllByText("Auto-skipped", {}, WAIT)).length).toBeGreaterThan(0);
  });

  it("offers Poster, Season, Title Card and Backdrop formats beside the view modes", async () => {
    renderAppWith("/metadata/artwork", () => undefined);
    const formats = await screen.findByRole("group", { name: "Artwork format" }, WAIT);
    for (const name of ["Poster", "Season", "Title Card", "Backdrop"])
      expect(within(formats).getByRole("button", { name })).toBeInTheDocument();
    expect(within(formats).getByRole("button", { name: "Poster" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    fireEvent.click(within(formats).getByRole("button", { name: "Backdrop" }));
    expect(within(formats).getByRole("button", { name: "Backdrop" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(screen.getByRole("group", { name: "Preview view" })).toBeInTheDocument();
  });

  it("splits the filter box into creator, language and text filters", () => {
    expect(parseSetFilter("textless")).toEqual({ language: "xx" });
    expect(parseSetFilter("@RedHeadJedi de")).toEqual({ creator: "RedHeadJedi", language: "de" });
    expect(parseSetFilter("minimal dark")).toEqual({ q: "minimal dark" });
  });

  it("shows owner text for MediUX error codes and keeps the typed body", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        Response.json(
          { error: { code: "preview_expired", message: "preview 42 expired", details: { id: "42" } } },
          { status: 410 },
        ),
      ),
    );
    const err = await mediuxApi
      .apply({ previewId: "42", assetIds: [], autoSync: false, skipTitleOverlays: false })
      .catch((e: unknown) => e);
    vi.unstubAllGlobals();
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).code).toBe("preview_expired");
    expect((err as ApiError).message).toBe(
      "This preview expired. Open the set again to refresh it.",
    );
  });
});
