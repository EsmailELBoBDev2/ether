import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { installLiveHardwareMock } from "../mock/hwaccel";
import { HardwareStatus } from "../pages/playback/Hardware";
import { renderApp } from "./harness";

const WAIT = { timeout: 4000 };
const GEN9_REASON =
  "Quick Sync is not supported on this Intel graphics generation in this build. Switch Hardware acceleration to VA-API.";

describe("Live hardware acceleration detection (#1313, #1314)", () => {
  it("shows the CPU fallback reason and runs Re-test even when hardware acceleration is on CPU", async () => {
    let stage: "cpu" | "testing" | "vaapi" = "cpu";
    const calls: { url: string; method: string }[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        calls.push({ url, method });
        if (url.endsWith("/status/hwaccel/retest") && method === "POST") {
          stage = "testing";
          setTimeout(() => {
            stage = "vaapi";
          }, 50);
          return Response.json({ ok: true });
        }
        if (url.endsWith("/status/hwaccel")) {
          if (stage === "cpu") {
            return Response.json({
              value: {
                os: "linux",
                ffmpeg: "8.0.1",
                hwaccel: { name: "none", encoders: ["libx264", "libx265"] },
                reason: GEN9_REASON,
              },
            });
          }
          if (stage === "testing") {
            return Response.json({
              value: {
                os: "linux",
                ffmpeg: "8.0.1",
                testing: true,
                hwaccel: { name: "none", encoders: ["libx264", "libx265"] },
                reason: GEN9_REASON,
              },
            });
          }
          return Response.json({
            value: {
              os: "linux",
              vendor: "intel",
              ffmpeg: "8.0.1",
              hwaccel: {
                name: "vaapi",
                device: "/dev/dri/renderD128",
                encoders: ["h264_vaapi", "hevc_vaapi"],
              },
            },
          });
        }
        return Response.json({ ok: true });
      }),
    );

    render(<HardwareStatus />);
    expect(await screen.findByText("Software only", {}, WAIT)).toBeInTheDocument();
    expect(screen.getByText(GEN9_REASON)).toBeInTheDocument();

    const retestBtn = screen.getByRole("button", { name: "Re-test" });
    expect(retestBtn).toBeEnabled();
    fireEvent.click(retestBtn);

    await waitFor(() =>
      expect(
        calls.some((c) => c.url.endsWith("/status/hwaccel/retest") && c.method === "POST"),
      ).toBe(true),
    );
    expect(await screen.findByText("Intel VA-API", {}, WAIT)).toBeInTheDocument();
    expect(screen.getByText(/Device \/dev\/dri\/renderD128/)).toBeInTheDocument();
  });

  it("updates Transcoding hardware live without restart when saving Hardware acceleration", async () => {
    renderApp("/playback/transcoding", {}, (fake) =>
      installLiveHardwareMock(fake, new URLSearchParams("hwaccel=gen9")),
    );

    expect(await screen.findByText("Software only", {}, WAIT)).toBeInTheDocument();
    expect(screen.getByText(GEN9_REASON)).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Hardware acceleration" }));
    fireEvent.click(await screen.findByRole("option", { name: "VA-API (Linux)" }));

    const saveBar = screen.getByRole("region", { name: "Unsaved changes" });
    fireEvent.click(within(saveBar).getByRole("button", { name: "Save changes" }));

    expect(await screen.findByText("Intel VA-API", {}, WAIT)).toBeInTheDocument();
    expect(screen.getByText(/Device \/dev\/dri\/renderD128/)).toBeInTheDocument();
    expect(screen.queryByText(/restart/i)).not.toBeInTheDocument();
  });
});
