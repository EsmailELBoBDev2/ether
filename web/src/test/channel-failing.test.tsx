import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ChannelFailing } from "../pages/livetv/ChannelFailing";

describe("a channel that doesn't work", () => {
  it("is named in words beside its sign", () => {
    const { container, rerender } = render(<ChannelFailing value="recently" />);
    expect(screen.getByText("Failed recently").querySelector("svg")).not.toBeNull();
    rerender(<ChannelFailing value="for_a_day" />);
    expect(screen.getByText("Down over a day").querySelector("svg")).not.toBeNull();
    rerender(<ChannelFailing />);
    expect(container.textContent).toBe("");
  });
});
