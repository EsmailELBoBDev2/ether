import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { setToken } from "../lib/api";
import { STAFF_ROUTES, staffCanOpen, type StaffSession } from "../lib/staff";
import Staff from "../pages/viewers/Staff";

afterEach(() => {
  cleanup();
  setToken("");
  vi.unstubAllGlobals();
});

const session = (permissions: string[], coOwner = false): StaffSession => ({
  id: 2,
  name: "Sam",
  role: { id: 1, name: "Mods", permissions, coOwner, members: 1 },
});

describe("staff sidebar", () => {
  it("shows the owner and co-owners everything", () => {
    expect(staffCanOpen(null, STAFF_ROUTES, "/server")).toBe(true);
    expect(staffCanOpen(session([], true), STAFF_ROUTES, "/server")).toBe(true);
  });
  it("shows a moderator only their areas", () => {
    const mod = session(["viewers.view", "logs.view"]);
    expect(staffCanOpen(mod, STAFF_ROUTES, "/")).toBe(true);
    expect(staffCanOpen(mod, STAFF_ROUTES, "/viewers")).toBe(true);
    expect(staffCanOpen(mod, STAFF_ROUTES, "/maintenance")).toBe(true);
    expect(staffCanOpen(mod, STAFF_ROUTES, "/server")).toBe(false);
    expect(staffCanOpen(mod, STAFF_ROUTES, "/plugins")).toBe(false);
  });
});

describe("Staff page", () => {
  it("lists roles and members and saves a role with a whole group checked", async () => {
    setToken("ether-admin-staff");
    const sent: { method: string; url: string; body?: unknown }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        sent.push({ method, url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
        let body: unknown = { ok: true };
        if (url.endsWith("/staff") && method === "GET")
          body = {
            roles: [{ id: 1, name: "Mods", permissions: ["viewers.view"], members: 1 }],
            members: [{ userId: 2, roleId: 1, name: "Sam", addedAt: "2026-12-07T10:00:00Z" }],
            catalog: [
              { key: "activity", permissions: ["activity.view", "activity.control"], routes: [] },
              { key: "viewers", permissions: ["viewers.view", "viewers.manage"], routes: [] },
            ],
            self: { owner: true },
          };
        if (url.endsWith("/users")) body = { users: [] };
        return new Response(JSON.stringify(body), {
          headers: { "Content-Type": "application/json" },
        });
      }),
    );
    render(
      <MemoryRouter>
        <Staff />
      </MemoryRouter>,
    );
    expect((await screen.findAllByText("Mods")).length).toBeGreaterThan(0);
    expect(screen.getByText("Sam")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /New role/ }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByRole("textbox"), { target: { value: "Helpers" } });
    const all = within(dialog).getByRole("checkbox", { name: "All of Activity" });
    fireEvent.click(all);
    expect((all as HTMLInputElement).checked).toBe(true);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(
        sent.find((s) => s.method === "POST" && s.url.endsWith("/staff/roles"))?.body,
      ).toMatchObject({
        name: "Helpers",
        coOwner: false,
        permissions: ["activity.control", "activity.view"],
      }),
    );
  });
});
