import { describe, expect, it } from "vitest";
import { validateFrame } from "../src/protocol";

// Shared fixtures (spec D16), bundled at build time.
const valid = import.meta.glob("../../protocol/fixtures/valid/*.json", { eager: true, import: "default" });
const invalid = import.meta.glob("../../protocol/fixtures/invalid/*.json", { eager: true, import: "default" });
const extra = import.meta.glob("../../protocol/fixtures/extra-fields/*.json", { eager: true, import: "default" });

describe("protocol fixtures", () => {
  it("has fixtures", () => {
    expect(Object.keys(valid).length).toBeGreaterThan(5);
    expect(Object.keys(invalid).length).toBeGreaterThan(3);
  });
  for (const [name, f] of Object.entries(valid)) {
    it(`accepts and round-trips ${name}`, () => {
      expect(validateFrame(f)).toBeNull();
      expect(JSON.parse(JSON.stringify(f))).toEqual(f);
    });
  }
  for (const [name, f] of Object.entries(invalid)) {
    it(`rejects ${name}`, () => expect(validateFrame(f)).not.toBeNull());
  }
  for (const [name, f] of Object.entries(extra)) {
    it(`ignores unknown fields in ${name}`, () => expect(validateFrame(f)).toBeNull());
  }
});
