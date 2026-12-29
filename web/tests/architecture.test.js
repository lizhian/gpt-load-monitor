import assert from "node:assert/strict";
import test from "node:test";
import { readdirSync, readFileSync } from "node:fs";
import ts from "typescript";

const assets = new URL("../assets/", import.meta.url);
const modules = new Map();
for (const file of readdirSync(assets).filter(name => name.endsWith(".js"))) {
  const source = readFileSync(new URL(file, assets), "utf8");
  modules.set(file, ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS));
}

function visit(node, check) {
  check(node);
  ts.forEachChild(node, child => visit(child, check));
}

function location(source, node) {
  const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
  return `${source.fileName}:${line + 1}`;
}

function imports(source) {
  const edges = new Set();
  visit(source, node => {
    let target;
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) {
      target = node.arguments[0];
    } else if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
      target = node.moduleSpecifier;
    }
    if (!target) return;
    assert.ok(ts.isStringLiteralLike(target), `${location(source, node)} cannot verify a computed import`);
    const path = target.text;
    assert.ok(path.startsWith("./") && modules.has(path.slice(2)), `${location(source, node)} missing local asset ${path}`);
    edges.add(path.slice(2));
  });
  return edges;
}

test("all embedded modules are reachable from the page with no import cycles", () => {
  const edges = new Map(Array.from(modules, ([file, source]) => [file, imports(source)]));
  const seen = new Set();
  function walk(file, ancestors) {
    assert.ok(!ancestors.includes(file), `import cycle: ${[...ancestors, file].join(" → ")}`);
    if (seen.has(file)) return;
    seen.add(file);
    for (const next of edges.get(file)) walk(next, [...ancestors, file]);
  }
  walk("dashboard.js", []);
  assert.deepEqual(seen, new Set(modules.keys()));
});

test("data projections stay independent of DOM and transport, and effects have one owner", () => {
  const pure = new Set(["format.js", "time.js", "section.js", "access-key-data.js"]);
  const owners = new Map([["fetch", "api.js"], ["localStorage", "cost.js"], ["getElementById", "dom.js"]]);
  for (const [file, source] of modules) {
    const data = file === "dashboard-data.js";
    if (pure.has(file) || data) {
      for (const dependency of imports(source)) {
        assert.ok(pure.has(dependency) || (data && dependency === "api.js"), `${file} depends on ${dependency}`);
      }
    }
    visit(source, node => {
      if (!ts.isIdentifier(node)) return;
      const owner = owners.get(node.text);
      if (owner) assert.equal(file, owner, `${location(source, node)} must use ${owner} for ${node.text}`);
      if ((pure.has(file) || data) && ["document", "window"].includes(node.text)) {
        assert.fail(`${location(source, node)} data processing must be browser-independent`);
      }
      if (["innerHTML", "outerHTML", "insertAdjacentHTML", "eval"].includes(node.text)) {
        assert.fail(`${location(source, node)} use textContent or createEl instead of ${node.text}`);
      }
    });
  }
});

test("static control references resolve to the right element in the embedded template", () => {
  const html = readFileSync(new URL("../index.html", import.meta.url), "utf8");
  const tags = new Map();
  for (const [, tag, id] of html.matchAll(/<([a-z][\w-]*)\b[^>]*?\sid="([\w-]+)"/gi)) {
    assert.ok(!tags.has(id), `duplicate ID ${id}`);
    tags.set(id, tag);
  }
  for (const source of modules.values()) {
    visit(source, node => {
      if (!ts.isCallExpression(node) || node.expression.text !== "byId") return;
      const [id, tag] = node.arguments;
      if (!ts.isStringLiteralLike(id)) return;
      const actual = tags.get(id.text);
      assert.ok(actual, `${location(source, node)} missing #${id.text}`);
      if (tag) assert.equal(actual, tag.text, `${location(source, node)} unexpected tag for #${id.text}`);
    });
  }
  for (const [, ids] of html.matchAll(/\s(?:aria-controls|aria-labelledby|aria-describedby|for|commandfor)="([^"]+)"/g)) {
    for (const id of ids.split(/\s+/)) assert.ok(tags.has(id), `unresolved control or label #${id}`);
  }
});
