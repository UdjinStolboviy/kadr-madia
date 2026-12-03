import { describe, expect, it } from "vitest";

import { canEnablePlatform } from "./platform";

const ok = { ackTerms: true, ackRights: true, typedSlug: "acme", slug: "acme", password: "pw" };

describe("canEnablePlatform", () => {
  it("accepts a complete confirmation", () => expect(canEnablePlatform(ok)).toBe(true));
  it("needs both checkboxes", () => {
    expect(canEnablePlatform({ ...ok, ackTerms: false })).toBe(false);
    expect(canEnablePlatform({ ...ok, ackRights: false })).toBe(false);
  });
  it("needs the exact slug", () => {
    expect(canEnablePlatform({ ...ok, typedSlug: "" })).toBe(false);
    expect(canEnablePlatform({ ...ok, typedSlug: "acm" })).toBe(false);
    expect(canEnablePlatform({ ...ok, typedSlug: "ACME" })).toBe(false);
    expect(canEnablePlatform({ ...ok, typedSlug: " acme " })).toBe(true);
  });
  it("needs the password", () => expect(canEnablePlatform({ ...ok, password: "" })).toBe(false));
});
