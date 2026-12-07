import { fireEvent, screen, waitFor } from "@testing-library/react";
import { beforeAll, describe, expect, it } from "vitest";
import { calls, renderApp } from "./harness";

beforeAll(async () => {
  await import("../pages/settings/pages");
});

const WAIT = { timeout: 4000 };

describe("Telemetry settings", () => {
  it("is off by default and saves the switch and endpoint", async () => {
    const { fake } = renderApp("/maintenance/logs");
    const exportSwitch = await screen.findByRole("switch", { name: "Send diagnostics" }, WAIT);
    expect(exportSwitch).not.toBeChecked();
    expect(exportSwitch).toBeEnabled();
    fireEvent.click(exportSwitch);
    const endpoint = screen.getByPlaceholderText("http://localhost:4318");
    fireEvent.change(endpoint, { target: { value: "http://collector.example:4318" } });
    const saves = screen.getAllByRole("button", { name: "Save changes" });
    fireEvent.click(saves[saves.length - 1]!);
    await waitFor(() => {
      expect(calls(fake, "PUT", "/config/telemetry")[0]?.body).toEqual({
        enabled: true,
        endpoint: "http://collector.example:4318",
      });
    }, WAIT);
    expect(fake.state.config.telemetry).toEqual({
      enabled: true,
      endpoint: "http://collector.example:4318",
    });
  });

  it("locks both controls and names the variable when the environment sets them", async () => {
    const { fake } = renderApp("/maintenance/logs", {}, (server) => {
      server.state.config.telemetry = { enabled: true, endpoint: "http://collector.example:4318" };
      server.state.boot.locked = ["telemetry.enabled", "telemetry.endpoint"];
      server.state.boot.environmentLocks = {
        "telemetry.enabled": "ETHER_OTEL",
        "telemetry.endpoint": "OTEL_EXPORTER_OTLP_ENDPOINT",
      };
    });
    const exportSwitch = await screen.findByRole("switch", { name: "Send diagnostics" }, WAIT);
    expect(exportSwitch).toBeChecked();
    expect(exportSwitch).toBeDisabled();
    expect(screen.getByPlaceholderText("http://localhost:4318")).toBeDisabled();
    expect(screen.getByText("Set by the ETHER_OTEL environment variable.")).toBeInTheDocument();
    expect(
      screen.getByText("Set by the OTEL_EXPORTER_OTLP_ENDPOINT environment variable."),
    ).toBeInTheDocument();
    fireEvent.click(exportSwitch);
    expect(calls(fake, "PUT", "/config/telemetry")).toHaveLength(0);
  });
});
