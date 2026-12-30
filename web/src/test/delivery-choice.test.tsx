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
    expect(choice).toHaveTextContent("Like the server");
    // Saved elsewhere after the drawer opened: the choice must not undo it.
    fake.state.config.server.mediaDeliveryProviders = { premiumize: "relay" };
    fireEvent.click(choice);
    fireEvent.click(await screen.findByRole("option", { name: "Redirect to the source" }));
    await waitFor(() =>
      expect(
        fake.state.calls.find((c) => c.method === "PUT" && c.path === "/config/server")?.body,
      ).toMatchObject({ mediaDeliveryProviders: { premiumize: "relay", realdebrid: "redirect" } }),
    );
  });

  it("offers no choice for a service whose files always play through Ether", async () => {
    renderApp("/sources/debrid?provider=1", {}, (fake) => {
      fake.state.config.debrid!.providers![1]!.kind = "offcloud";
    });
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
