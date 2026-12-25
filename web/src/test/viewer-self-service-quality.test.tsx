import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { ViewerSelfService } from "../pages/viewers/ViewerSelfService";

it("lets the owner choose a locked viewer's preferred quality", async () => {
  let preferredQuality = "auto";
  const bodies: unknown[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_url: string, init?: RequestInit) => {
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { preferredQuality: string };
        bodies.push(body);
        preferredQuality = body.preferredQuality;
      }
      return new Response(
        JSON.stringify({
          owner: false,
          kid: false,
          keys: ["quality"],
          viewerKeys: ["quality"],
          locks: { quality: true },
          adultLibraries: [],
          preferredQuality,
        }),
      );
    }),
  );
  render(<ViewerSelfService id={7} />);
  fireEvent.change(await screen.findByLabelText("Preferred quality"), {
    target: { value: "720p" },
  });
  await waitFor(() => expect(screen.getByLabelText("Preferred quality")).toHaveValue("720p"));
  expect(bodies).toEqual([{ preferredQuality: "720p" }]);
  expect(screen.getByLabelText("Lock Quality")).toBeChecked();
});
