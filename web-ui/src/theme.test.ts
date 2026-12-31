import { describe, it, expect } from "vitest";
import { theme, statusColor, statusBg } from "./theme";

describe("statusColor", () => {
  it("maps each status to a palette color", () => {
    expect(statusColor("ok")).toBe(theme.green);
    expect(statusColor("timeout")).toBe(theme.red);
    expect(statusColor("error")).toBe(theme.red);
    expect(statusColor("unsupported")).toBe(theme.yellow);
    expect(statusColor("unknown")).toBe(theme.textDim);
    expect(statusColor("something-else")).toBe(theme.textDim);
  });
});

describe("statusBg", () => {
  it("gives unsupported its own caution background, distinct from ok/error", () => {
    expect(statusBg("unsupported")).toBe(theme.yellowDim);
    expect(statusBg("unsupported")).not.toBe(statusBg("ok"));
    expect(statusBg("unsupported")).not.toBe(statusBg("error"));
    expect(statusBg("unknown")).toBe("rgba(110, 118, 129, 0.15)");
  });
});
