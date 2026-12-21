import { screen } from "@testing-library/react";
import { expect, it } from "vitest";
import { renderApp } from "../../test/harness";

it("disables the database maintenance task alongside Check again during an upgrade", async () => {
  renderApp("/maintenance/database", { upgradingDatabase: true, upgradeProgress: true });
  expect(
    await screen.findByText("About 45% complete · About 23 min left for this step"),
  ).toBeVisible();
  expect(await screen.findByRole("button", { name: "Check again" })).toBeDisabled();
  expect(await screen.findByRole("button", { name: "Run now" })).toBeDisabled();
});

it("offers database maintenance when there is no upgrade", async () => {
  renderApp("/maintenance/database");
  expect(await screen.findByRole("button", { name: "Run now" })).toBeEnabled();
});
