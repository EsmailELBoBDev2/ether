import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeAll, describe, expect, it } from "vitest";
import { renderApp } from "./harness";

beforeAll(async () => {
  await import("../pages/sources/Sources");
});

const WAIT = { timeout: 15_000 };

describe("delivery for one debrid service", () => {
  it("saves the account's service choice into the server setting", async () => {
    const { fake } = renderApp("/sources/debrid?provider=0");
    const drawer = await screen.findByRole("dialog", { name: "Real-Debrid" }, WAIT);
    const choice = await within(drawer).findByRole("button", { name: "Media delivery" }, WAIT);
    // Nothing saved is Relay: the server's setting does not cover Real-Debrid.
    expect(choice).toHaveTextContent("Relay through Ether");
    expect(within(drawer).getByRole("button", { name: "About Media delivery" })).toBeVisible();
    // Saved elsewhere after the drawer opened: the choice must not undo it.
    fake.state.config.server.mediaDeliveryProviders = { premiumize: "relay" };
    fireEvent.click(choice);
    expect(screen.queryByRole("option", { name: "Like the server" })).toBeNull();
    fireEvent.click(await screen.findByRole("option", { name: "Redirect to the source" }));
    await waitFor(() =>
      expect(
        fake.state.calls.find((c) => c.method === "PUT" && c.path === "/config/server")?.body,
      ).toMatchObject({ mediaDeliveryProviders: { premiumize: "relay", realdebrid: "redirect" } }),
    );
  });

  it("deletes the entry when Relay is chosen", async () => {
    const { fake } = renderApp("/sources/debrid?provider=0", {}, (fake) => {
      fake.state.config.server.mediaDeliveryProviders = { realdebrid: "auto" };
    });
    const drawer = await screen.findByRole("dialog", { name: "Real-Debrid" }, WAIT);
    const choice = await within(drawer).findByRole("button", { name: "Media delivery" }, WAIT);
    fireEvent.click(choice);
    fireEvent.click(await screen.findByRole("option", { name: "Relay through Ether" }));
    await waitFor(() => expect(choice).toHaveTextContent("Relay through Ether"));
    expect(
      fake.state.calls.find((c) => c.method === "PUT" && c.path === "/config/server")?.body,
    ).toMatchObject({ mediaDeliveryProviders: {} });
    expect(fake.state.config.server.mediaDeliveryProviders).toEqual({});
  });

  it("keeps Like the server for Debridge, which the server's setting covers", async () => {
    renderApp("/sources/debrid?provider=1", {}, (fake) => {
      fake.state.config.debrid!.providers![1]!.kind = "debridge";
    });
    const drawer = await screen.findByRole("dialog", { name: "TorBox backup" }, WAIT);
    const choice = await within(drawer).findByRole("button", { name: "Media delivery" }, WAIT);
    expect(choice).toHaveTextContent("Like the server");
  });

  it("offers no choice for TorBox", async () => {
    renderApp("/sources/debrid?provider=1");
    const drawer = await screen.findByRole("dialog", { name: "TorBox backup" }, WAIT);
    await within(drawer).findByRole("button", { name: "Service" }, WAIT);
    expect(within(drawer).queryByRole("button", { name: "Media delivery" })).toBeNull();
  });

  it("is locked when the environment sets it", async () => {
    renderApp("/sources/debrid?provider=0", {
      bootstrap: {
        environmentLocks: {
          "server.mediaDeliveryProviders": "ETHER_MEDIA_DELIVERY_PROVIDERS",
        },
      },
    });
    const drawer = await screen.findByRole("dialog", { name: "Real-Debrid" }, WAIT);
    expect(
      await within(drawer).findByRole("button", { name: "Media delivery" }, WAIT),
    ).toBeDisabled();
    expect(
      within(drawer).getByText("Set by the ETHER_MEDIA_DELIVERY_PROVIDERS environment variable."),
    ).toBeVisible();
  });
});
