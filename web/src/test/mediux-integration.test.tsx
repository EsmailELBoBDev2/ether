import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { calls } from "./harness";
import { renderAppWith } from "./routes";

const wait = { timeout: 4000 };

describe("MediUX integration setting", () => {
  it("is enabled by default, opens title artwork, and removes the provider tab while disabled", async () => {
    const { fake } = renderAppWith("/services", () => undefined);
    const card = await screen.findByRole("article", { name: "MediUX" }, wait);
    expect(
      within(card).getByText(
        "Community poster sets for movies, shows and seasons. No account needed.",
      ),
    ).toBeVisible();
    const toggle = within(card).getByRole("switch", { name: "MediUX enabled" });
    const open = within(card).getByRole("button", { name: "Open title artwork" });
    expect(toggle).toBeChecked();

    open.focus();
    fireEvent.click(open);
    let drawer = await screen.findByRole("dialog", { name: "Title artwork" }, wait);
    expect(
      await within(drawer).findByRole("tab", { name: "MediUX Sets", selected: true }, wait),
    ).toBeVisible();
    fireEvent.click(within(drawer).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(open).toHaveFocus(), wait);

    fireEvent.click(toggle);
    await waitFor(() => expect(toggle).not.toBeChecked(), wait);
    expect(calls(fake, "PUT", "/config/mediux")[0]?.body).toEqual({ disabled: true });
    fireEvent.click(open);
    drawer = await screen.findByRole("dialog", { name: "Title artwork" }, wait);
    expect(
      await within(drawer).findByRole("tab", { name: "TMDB", selected: true }, wait),
    ).toBeVisible();
    expect(within(drawer).queryByRole("tab", { name: "MediUX Sets" })).toBeNull();
    expect(within(drawer).queryByRole("button", { name: "Import URL / YAML" })).toBeNull();
    expect(calls(fake, "GET", "/artwork/mediux/sets")).toHaveLength(0);
    fireEvent.click(within(drawer).getByRole("button", { name: "Close" }));

    await waitFor(
      () => expect(screen.queryByRole("dialog", { name: "Title artwork" })).toBeNull(),
      wait,
    );
    fireEvent.click(toggle);
    await waitFor(() => expect(toggle).toBeChecked(), wait);
    expect(calls(fake, "PUT", "/config/mediux")[1]?.body).toEqual({ disabled: false });
  });

  it("does not request MediUX sets for a chosen title while the integration is off", async () => {
    const { fake } = renderAppWith("/metadata/artwork", (method, path) => {
      if (method === "GET" && path === "/config/mediux") {
        return { section: "mediux", value: { disabled: true } };
      }
    });
    fireEvent.click(await screen.findByRole("button", { name: "Artwork" }, wait));
    const drawer = await screen.findByRole("dialog", { name: "Title artwork" }, wait);
    expect(
      await within(drawer).findByRole("tab", { name: "TMDB", selected: true }, wait),
    ).toBeVisible();
    expect(within(drawer).queryByRole("tab", { name: "MediUX Sets" })).toBeNull();
    expect(calls(fake, "GET", "/artwork/mediux/sets")).toHaveLength(0);
    expect(calls(fake, "GET", "/artwork/mediux/applications")).toHaveLength(0);
  });
});
