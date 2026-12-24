import { SELF } from "cloudflare:test";
import { expect, it } from "vitest";

it("shows the start page", async () => {
  const res = await SELF.fetch("https://example.org/");
  expect(res.status).toBe(200);
  expect(await res.text()).toContain("<h1>__NAME__</h1>");
  expect(res.headers.get("content-security-policy")).toContain("default-src 'none'");
});

it("says so when there is nothing", async () => {
  expect((await SELF.fetch("https://example.org/nothing")).status).toBe(404);
});
