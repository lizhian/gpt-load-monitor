import test from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";

const assets = new URL("../assets/", import.meta.url);
const css = readFileSync(new URL("styles.css", assets), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
const scripts = readdirSync(assets).filter(name => name.endsWith(".js"))
  .map(name => readFileSync(new URL(name, assets), "utf8")).join("\n");

test("CSS and canvas token references resolve to declared or dynamically measured values", () => {
  const definitions = new Set([
    ...Array.from(css.matchAll(/(?:^|[{;\s])(--[\w-]+)\s*:/gm), m => m[1]),
    ...Array.from(scripts.matchAll(/\.setProperty\(["'](--[\w-]+)["']/g), m => m[1]),
  ]);
  const references = new Set([
    ...Array.from(css.matchAll(/var\(\s*(--[\w-]+)/g), m => m[1]),
    ...Array.from(scripts.matchAll(/\.getPropertyValue\(["'](--[\w-]+)["']/g), m => m[1]),
  ]);
  assert.deepEqual([...references].filter(key => !definitions.has(key)), []);
});

test("each AccessKey legend swatch uses its corresponding canvas palette index", () => {
  const palette = Array.from(css.matchAll(/--ak-series-(\d+):/g), m => Number(m[1]));
  const swatches = Array.from(css.matchAll(/\.ak-series-color--(\d+)\s*\{\s*--series-color:\s*var\(--ak-series-(\d+)\)/g));
  assert.ok(palette.length > 1);
  assert.deepEqual(palette, Array.from({ length: palette.length }, (_, i) => i));
  assert.deepEqual(swatches.map(m => Number(m[1])), palette);
  assert.deepEqual(swatches.map(m => Number(m[2])), palette);
});
