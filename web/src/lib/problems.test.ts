import { afterEach, describe, expect, it } from "vitest";
import { loadLocale } from "../i18n";
import { problemLine, problemText } from "./problems";

afterEach(() => loadLocale("en"));

describe("problem copy", () => {
  it("renders from the key in the active language and falls back to the English", async () => {
    const key = "problems.playback.never_started.headline";
    expect(problemText(key, { name: "Den TV", count: 1 }, "x")).toBe(
      "Den TV couldn't start 1 title",
    );
    await loadLocale("de");
    expect(problemText(key, { name: "Den TV", count: 3 }, "x")).toBe(
      "Den TV konnte 3 Titel nicht starten",
    );
    expect(problemText("problems.not_a_key", {}, "As sent")).toBe("As sent");
    expect(problemLine({ label: "As sent" })).toBe("As sent");
  });
});
