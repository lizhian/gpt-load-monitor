import test from "node:test";
import assert from "node:assert/strict";
import { relativeCost } from "../assets/cost.js";
import { groupModelRoutes } from "../assets/usage.js";

test("relative USD and CNY use the same ratio and never treat missing prices as free", () => {
  assert.equal(relativeCost(2, 0.5, false), "$1.00");
  assert.equal(relativeCost(2, 0.5, true), "¥6.70");
  assert.equal(relativeCost(0, 0.5, true), "¥0.00");
  assert.equal(relativeCost(10, 0, true), "—");
  assert.equal(relativeCost(10, undefined, false), "—");
});

test("route groups sort by measured traffic, retain aliases and share a global denominator", () => {
  const routes = [
    { upstream_model: "x", client_model: "alias", request_count: 2 },
    { upstream_model: "y", client_model: "alias", request_count: 4 },
    { upstream_model: "x", client_model: "x", request_count: 6 },
  ];
  const { total, targets } = groupModelRoutes(routes);
  assert.equal(total, 12);
  assert.deepEqual(targets.map(t => [t.name, t.count]), [["x", 8], ["y", 4]]);
  assert.equal(targets[0].sources[0].client_model, "x");
  assert.equal(targets[0].sources[0].request_count / total, 0.5);
  assert.equal(routes[0].client_model, "alias");
  assert.deepEqual(groupModelRoutes([]), { targets: [], total: 0 });
});
