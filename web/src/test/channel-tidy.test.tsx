import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { ChannelExceptions, TidyPreview } from "../pages/livetv/ChannelTidy";
import { ChannelsWorkspace } from "../pages/livetv/ChannelsWorkspace";
import { createFakeServer } from "../mock/server";
import { changedChannelFields, emptyChannel, tv } from "../pages/livetv/model";
import { tidy, type Page } from "../pages/livetv/tidy";
import { createTidyMock } from "../mock/channelTidy";

const a = { sourceId: "a", group: "Weekend" };
const b = { sourceId: "b", group: "Weekend" };
const sample = {
  ...emptyChannel(),
  kind: "iptv" as const,
  ...a,
  id: "one",
  number: "412",
  name: "US| Harbor FHD",
};
const page: Page = { revision: "v1", total: 1, rows: [{ ...sample, nextName: "Harbor" }] };
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

function workspace() {
  const reload = vi.fn();
  render(
    <ChannelsWorkspace
      channels={[sample, { ...sample, ...b, id: "two", number: "413" }]}
      sources={[]}
      coverage={null}
      ownerGroups={[
        { id: "one", name: "Home", groups: [], channels: ["one"] },
        { id: "two", name: "Away", groups: [], channels: ["two"] },
      ]}
      scope={{ kind: "every" }}
      onScopeChange={vi.fn()}
      query="unrelated"
      filter="all"
      onFilterChange={vi.fn()}
      sort="number"
      onSortChange={vi.fn()}
      missingCount={0}
      selectedChannelId={null}
      busy={false}
      onOpenChannel={vi.fn()}
      onTidySaved={reload}
      onSaveOwnerGroups={vi.fn()}
      onUpdateOwnerGroups={vi.fn()}
      onSetChannelsApp={vi.fn()}
      onUpdateChannels={vi.fn()}
      onRenumberChannels={vi.fn()}
    />,
  );
  return reload;
}

it("previews exact groups across providers despite the channel filter and cancels without applying", async () => {
  vi.spyOn(tidy, "policies").mockResolvedValue({
    clean: { all: true, except: [b] },
  });
  const preview = vi.spyOn(tidy, "preview").mockResolvedValue(page);
  const apply = vi.spyOn(tidy, "apply");
  workspace();
  expect(await screen.findAllByText("Clean up on")).toHaveLength(3);
  fireEvent.click(screen.getByLabelText("a · Weekend"));
  expect(screen.getByText("Restore names and logos")).toBeEnabled();
  fireEvent.click(screen.getByLabelText("b · Weekend"));
  fireEvent.click(screen.getByText("Clean up"));
  await screen.findByText("Harbor");
  expect(preview.mock.calls[0]?.[0]).toEqual({ action: "clean", groups: [a, b], restore: false });
  fireEvent.keyDown(window, { key: "Escape" });
  expect(screen.queryByText("Harbor")).toBeNull();
  expect(apply).not.toHaveBeenCalled();
});

it("selects all reviewed groups and reloads after applying", async () => {
  vi.spyOn(tidy, "policies").mockResolvedValue({ clean: {} });
  vi.spyOn(tidy, "preview").mockResolvedValue(page);
  const apply = vi.spyOn(tidy, "apply").mockResolvedValue({ changed: 1 });
  const reload = workspace();
  fireEvent.click(screen.getByText("All groups"));
  await waitFor(() => expect(screen.getByText("Clean up")).toBeEnabled());
  fireEvent.click(screen.getByText("Clean up"));
  await screen.findByText("Harbor");
  fireEvent.click(screen.getByText("Apply"));
  await waitFor(() => expect(reload).toHaveBeenCalledOnce());
  expect(apply).toHaveBeenCalledWith(
    { all: true, action: "clean", restore: false },
    "v1",
    new Set(),
  );
});

it("uses owner IDs including selections outside the group search", async () => {
  vi.spyOn(tidy, "policies").mockResolvedValue({ clean: { all: true } });
  const preview = vi.spyOn(tidy, "preview").mockResolvedValue(page);
  workspace();
  await screen.findAllByText("Clean up on");
  fireEvent.click(screen.getByRole("button", { name: "New" }));
  fireEvent.click(await screen.findByText("Manage groups…"));
  const drawer = within(await screen.findByRole("dialog", { name: "Manage groups" }));
  fireEvent.click(drawer.getByText("Home"));
  fireEvent.change(drawer.getByRole("searchbox"), { target: { value: "Away" } });
  fireEvent.click(drawer.getByText("Away"));
  fireEvent.click(drawer.getByText("Restore names and logos"));
  await screen.findByText("Harbor");
  expect(
    within(screen.getByRole("region", { name: "Channel preview" })).queryByRole("checkbox"),
  ).toBeNull();
  expect(preview.mock.calls[0]?.[0]).toEqual({
    groups: [{ ownerGroupId: "one" }, { ownerGroupId: "two" }],
    action: "clean",
    restore: true,
  });
});

it("preserves exclusions across pages and requires another review on conflict", async () => {
  const preview = vi
    .spyOn(tidy, "preview")
    .mockResolvedValueOnce({ ...page, total: 2 })
    .mockResolvedValueOnce({ ...page, total: 2, revision: "revised" })
    .mockResolvedValueOnce({
      ...page,
      total: 2,
      revision: "revised",
      rows: [{ ...sample, id: "two", nextName: "Other", hidden: true }],
    })
    .mockResolvedValue({ ...page, revision: "v2" });
  const apply = vi
    .spyOn(tidy, "apply")
    .mockRejectedValueOnce({ status: 409 })
    .mockResolvedValue({ changed: 1 });
  render(
    <TidyPreview request={{ action: "clean", all: true }} onSaved={vi.fn()} onCancel={vi.fn()} />,
  );
  fireEvent.click(await screen.findByText("Harbor"));
  expect(screen.getByText("Apply")).toBeDisabled();
  await waitFor(() => expect(screen.getByText("Next")).toBeEnabled());
  expect(preview.mock.calls[1]?.[3]).toBe("v1");
  expect(preview.mock.calls[1]?.[5]).toEqual([]);
  expect(preview.mock.calls[1]?.[4]).toEqual(new Set(["one"]));
  fireEvent.click(screen.getByText("Next"));
  await screen.findByText("Hidden");
  expect(preview.mock.calls[2]?.[1]).toBe(1);
  expect(preview.mock.calls[2]?.[3]).toBe("revised");
  fireEvent.click(screen.getByText("Apply"));
  await screen.findByRole("alert");
  expect(apply.mock.calls[0]?.[1]).toBe("revised");
  expect(apply.mock.calls[0]?.[2]).toEqual(new Set(["one"]));
  expect(screen.queryByText("Apply")).toBeNull();
  fireEvent.click(screen.getByText("Refresh preview"));
  await screen.findByText("Harbor");
  fireEvent.click(screen.getByText("Apply"));
  expect(apply).toHaveBeenLastCalledWith({ action: "clean", all: true }, "v2", new Set());
});

it("checks the prior revision on a second-page exclusion and shows related rows read-only", async () => {
  const preview = vi
    .spyOn(tidy, "preview")
    .mockResolvedValueOnce({
      ...page,
      total: 2,
      selected: 1,
      rows: [{ ...sample, nextName: "Harbor", related: true }],
    })
    .mockResolvedValueOnce({
      ...page,
      total: 2,
      selected: 1,
      rows: [{ ...sample, id: "two", nextName: "Other" }],
    })
    .mockRejectedValueOnce({ status: 409 });
  const apply = vi.spyOn(tidy, "apply");
  render(
    <TidyPreview request={{ action: "clean", all: true }} onSaved={vi.fn()} onCancel={vi.fn()} />,
  );
  await screen.findByText("Harbor");
  expect(screen.queryByRole("checkbox")).toBeNull();
  fireEvent.click(screen.getByText("Next"));
  fireEvent.click(await screen.findByText("Other"));
  await screen.findByRole("alert");
  expect(preview.mock.calls[2]?.[1]).toBe(1);
  expect(preview.mock.calls[2]?.slice(3)).toEqual(["v1", new Set(["two"]), []]);
  expect(apply).not.toHaveBeenCalled();
});

it("keeps the current page and its history when an exclusion is accepted", async () => {
  const last = {
    ...page,
    total: 2,
    rows: [{ ...sample, id: "two", nextName: "Other" }],
  };
  const preview = vi
    .spyOn(tidy, "preview")
    .mockResolvedValueOnce({ ...page, total: 2 })
    .mockResolvedValueOnce(last)
    .mockResolvedValueOnce({ ...last, revision: "v2" })
    .mockResolvedValueOnce({ ...page, total: 2, revision: "v2" });
  render(
    <TidyPreview request={{ action: "clean", all: true }} onSaved={vi.fn()} onCancel={vi.fn()} />,
  );
  fireEvent.click(await screen.findByText("Next"));
  fireEvent.click(await screen.findByText("Other"));
  await waitFor(() => expect(screen.getByText("Previous")).toBeEnabled());
  expect(preview.mock.calls.map((args) => args[1])).toEqual([0, 1, 1]);
  fireEvent.click(screen.getByText("Previous"));
  await screen.findByText("Harbor");
  expect(preview.mock.calls[3]?.[3]).toBe("v2");
});

it("shows changed earlier proposals before applying the current selection", async () => {
  const second = {
    ...page,
    total: 2,
    rows: [{ ...sample, id: "two", nextName: "Other" }],
  };
  vi.spyOn(tidy, "preview")
    .mockResolvedValueOnce({ ...page, total: 2 })
    .mockResolvedValueOnce(second)
    .mockResolvedValueOnce({
      ...second,
      revision: "v2",
      revised: [{ ...sample, name: "Harbor", nextName: "Harbor HD", related: true }],
    });
  const apply = vi.spyOn(tidy, "apply").mockResolvedValue({ changed: 1 });
  render(
    <TidyPreview request={{ action: "clean", all: true }} onSaved={vi.fn()} onCancel={vi.fn()} />,
  );
  fireEvent.click(await screen.findByText("Next"));
  fireEvent.click(await screen.findByText("Other"));
  await screen.findByText("Harbor HD");
  expect(screen.queryByText("Apply")).toBeNull();
  expect(screen.queryByRole("checkbox")).toBeNull();
  fireEvent.click(screen.getByText("Done"));
  expect(screen.getByText("Other")).toBeInTheDocument();
  fireEvent.click(screen.getByText("Apply"));
  expect(apply).toHaveBeenCalledWith({ action: "clean", all: true }, "v2", new Set(["two"]));
});

it("restores headings and protects unsaved edits", async () => {
  const preview = vi.spyOn(tidy, "preview").mockResolvedValue(page);
  const channel = {
    ...sample,
    providerName: "Original label",
    tidy: { heading: true },
  };
  const props = { channel, onSaved: vi.fn() };
  const view = render(<ChannelExceptions {...props} dirty />);
  expect(screen.getByText("Restore")).toBeDisabled();
  view.rerender(<ChannelExceptions {...props} />);
  fireEvent.click(screen.getByText("Restore"));
  await screen.findByText("Harbor");
  expect(preview.mock.calls[0]?.[0]).toEqual({
    action: "clean",
    restore: true,
    channelIds: ["one"],
  });
});

it("mock respects an overlapping owner rule and single-channel restore", () => {
  const mock = createTidyMock();
  const channel = { ...sample };
  const save = (selection: object) => {
    const body = { action: "clean", ...selection };
    const run = (path: string, data: object) =>
      mock("POST /tidy/" + path, data, [channel], () => ["home"]);
    const { revision } = run("preview", body).body as Page;
    run("apply", { ...body, revision });
  };
  save({ groups: [{ ownerGroupId: "home" }] });
  save({ all: true });
  expect(channel.name).toBe("Harbor");
  save({ groups: [a], restore: true });
  expect(channel.name).toBe("Harbor");
  save({ channelIds: ["one"], restore: true });
  expect(channel.name).toBe(sample.name);
  expect(channel.tidy?.keepOriginal).toBe(true);
});

it("applies cleanup through the owner API and restores names and headings", async () => {
  window.history.replaceState(null, "", "/?tidyFixture=1");
  const server = createFakeServer();
  vi.stubGlobal("fetch", server.fetch);
  const signal = new AbortController().signal;
  const clean = { action: "clean", all: true } as const;
  const first = await tidy.preview(clean, 0, signal);
  expect(first.rows).toContainEqual(
    expect.objectContaining({ name: "US| Harbor Sports FHD VIP", nextName: "Harbor Sports" }),
  );
  await tidy.apply(clean, first.revision, new Set());
  await expect(tidy.apply(clean, first.revision, new Set())).rejects.toMatchObject({ status: 409 });
  expect((await tv.channel("tidy-2")).tidy?.heading).toBe(true);
  await tv.editChannel("tidy-0", { favorite: true });
  expect((await tv.channel("tidy-0")).name).toBe("Harbor Sports");
  const undo = { ...clean, restore: true };
  await tidy.apply(undo, (await tidy.preview(undo, 0, signal)).revision, new Set());
  expect((await tv.channel("tidy-0")).name).toBe("US| Harbor Sports FHD VIP");
  expect((await tv.channel("tidy-2")).tidy?.heading).toBeFalsy();
  expect((await tv.channel("tidy-0")).favorite).toBe(true);
});

it("does not offer restore for an ordinary channel", () => {
  render(<ChannelExceptions channel={{ ...sample, tidy: {} }} onSaved={vi.fn()} />);
  expect(screen.queryByRole("button")).toBeNull();
});

it("shows a deleted group inline without saving a partial change", async () => {
  vi.spyOn(tidy, "preview").mockResolvedValue(page);
  vi.spyOn(tidy, "apply").mockRejectedValue({ status: 409, code: "group_removed" });
  const onSaved = vi.fn();
  render(
    <TidyPreview
      request={{ action: "clean", groups: [{ ownerGroupId: "home" }] }}
      onCancel={vi.fn()}
      onSaved={onSaved}
    />,
  );
  await screen.findByText("Harbor");
  fireEvent.click(screen.getByText("Apply"));
  expect(await screen.findByText("A selected group was removed during cleanup.")).toBeVisible();
  expect(onSaved).not.toHaveBeenCalled();
});

it("sends just the favourite when the editor still shows a previous name", () => {
  const channel = { ...sample, name: "Harbor", favorite: false };
  expect(changedChannelFields(channel, { ...channel, favorite: true })).toEqual({ favorite: true });
  expect(changedChannelFields(channel, { ...channel, name: "Pines" })).toEqual({
    name: "Pines",
  });
});

it("shows saved exceptions unchecked and re-enables them explicitly", async () => {
  const preview = vi
    .spyOn(tidy, "preview")
    .mockResolvedValueOnce({
      ...page,
      selected: 0,
      rows: [{ ...sample, nextName: "Unchanged", excluded: true }],
    })
    .mockResolvedValueOnce({ ...page, revision: "v2", selected: 1 });
  const apply = vi.spyOn(tidy, "apply").mockResolvedValue({ changed: 1 });
  render(
    <TidyPreview request={{ action: "clean", all: true }} onSaved={vi.fn()} onCancel={vi.fn()} />,
  );
  await screen.findByText("Unchanged");
  expect(screen.getByRole("checkbox")).not.toBeChecked();
  fireEvent.click(screen.getByText("Unchanged"));
  await screen.findByText("Harbor");
  expect(preview.mock.calls[1]?.[0]).toMatchObject({ include: ["one"] });
  fireEvent.click(screen.getByText("Apply"));
  expect(apply).toHaveBeenCalledWith(
    { action: "clean", all: true, include: ["one"] },
    "v2",
    new Set(),
  );
});

it("pages through revised proposals before enabling Apply", async () => {
  const revised = {
    ...page,
    total: 2,
    selected: 1,
    revision: "v2",
    revisedTotal: 2,
  };
  const preview = vi
    .spyOn(tidy, "preview")
    .mockResolvedValueOnce(page)
    .mockResolvedValueOnce({
      ...revised,
      revised: [{ ...sample, id: "two", nextName: "First revision" }],
    })
    .mockResolvedValueOnce({
      ...revised,
      revised: [{ ...sample, id: "three", nextName: "Last revision" }],
    });
  render(
    <TidyPreview request={{ action: "clean", all: true }} onSaved={vi.fn()} onCancel={vi.fn()} />,
  );
  fireEvent.click(await screen.findByText("Harbor"));
  await screen.findByText("First revision");
  expect(screen.queryByText("Done")).toBeNull();
  expect(screen.queryByText("Apply")).toBeNull();
  fireEvent.click(screen.getByText("Next"));
  await screen.findByText("Last revision");
  expect(preview.mock.calls[2]?.[0]).toMatchObject({ revisedOffset: 1 });
  expect(screen.queryByText("First revision")).toBeNull();
  fireEvent.click(screen.getByText("Done"));
  expect(screen.getByText("Apply")).toBeEnabled();
});
