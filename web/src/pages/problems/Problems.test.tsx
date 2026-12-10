import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it } from "vitest";
import { resetProblemSummaryForTests } from "../../lib/problems";
import { renderApp } from "../../test/harness";
import { problemsFetch } from "./fixtures.test-data";

const WAIT = { timeout: 4000 };

beforeAll(async () => {
  await import("./Problems");
});

afterEach(() => resetProblemSummaryForTests());

/** The console with the Problems API answered from fixtures. */
function renderProblems(path: string) {
  let api!: ReturnType<typeof problemsFetch>;
  const out = renderApp(path, {}, (fake) => {
    api = problemsFetch(fake.fetch.bind(fake));
    fake.fetch = api.handler as typeof fake.fetch;
  });
  return { ...out, api };
}

describe("Problems", () => {
  it("lists open problems, counts them in the sidebar and turns the health pill amber", async () => {
    renderProblems("/problems");
    expect(
      await screen.findByText("Living Room TV couldn't start 3 titles", {}, WAIT),
    ).toBeInTheDocument();
    expect(screen.getByText("My Indexer ran out of searches for today")).toBeInTheDocument();
    expect(screen.queryByText("Last night's backup didn't finish")).toBeNull();
    const pill = await screen.findByRole("link", { name: "Server health: 2 problems" }, WAIT);
    expect(pill).toHaveAttribute("href", "/problems");
    expect(screen.getAllByLabelText("2 open problems").length).toBeGreaterThan(0);
  });

  it("opens a problem in a drawer with its fix, timeline and saved log lines", async () => {
    const { api } = renderProblems("/problems/open");
    fireEvent.click(await screen.findByText("Living Room TV couldn't start 3 titles", {}, WAIT));
    const drawer = within(
      await screen.findByRole("dialog", { name: "Living Room TV couldn't start 3 titles" }, WAIT),
    );
    expect(await drawer.findByText(/never started on Living Room TV/, {}, WAIT)).toBeVisible();
    expect(drawer.getByText("Tried a backup release for each title.")).toBeInTheDocument();
    expect(drawer.getByRole("link", { name: "Check the Usenet providers" })).toHaveAttribute(
      "href",
      "/sources/usenet",
    );
    expect(drawer.getByText("Sam, Riley")).toBeInTheDocument();
    const timeline = within(drawer.getByRole("list", { name: "Timeline" }));
    expect(timeline.getAllByRole("listitem")).toHaveLength(5);
    expect(drawer.queryByText("playback start timed out")).toBeNull();
    fireEvent.click(timeline.getByRole("button", { name: "2 log lines" }));
    expect(drawer.getByText("segment fetch slow")).toBeInTheDocument();

    fireEvent.click(drawer.getByRole("button", { name: "Resolve" }));
    await waitFor(() => expect(api.posts).toContain("resolve:prb_play_livingroom"), WAIT);
    expect(await drawer.findByRole("button", { name: "Reopen" }, WAIT)).toBeInTheDocument();
  });

  it("keeps the logs and server checks under Problems, not Maintenance", async () => {
    renderProblems("/problems/logs");
    expect(await screen.findByRole("log", { name: "Server logs" }, WAIT)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Server checks" }));
    const checks = within(await screen.findByRole("dialog", { name: "Server checks" }, WAIT));
    expect(await checks.findByRole("heading", { name: "Crash watcher" }, WAIT)).toBeVisible();
    expect(await checks.findByLabelText("Serve test files", {}, WAIT)).toBeInTheDocument();
  });
});
