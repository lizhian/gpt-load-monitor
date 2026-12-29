import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { posix, sep } from "node:path";
import ts from "typescript";

const assets = new URL("../assets/", import.meta.url);
export const modules = new Map();
for (const name of readdirSync(assets, { recursive: true }).sort()) {
  if (!name.endsWith(".js")) continue;
  const file = name.split(sep).join("/");
  const source = readFileSync(new URL(file, assets), "utf8");
  modules.set(file, ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS));
}

export function visit(node, check) {
  check(node);
  ts.forEachChild(node, child => visit(child, check));
}

export function location(source, node) {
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
    const specifier = target.text;
    const file = posix.join(posix.dirname(source.fileName), specifier);
    const relative = specifier.startsWith("./") || specifier.startsWith("../");
    assert.ok(relative && modules.has(file), `${location(source, node)} missing local asset ${specifier}`);
    edges.add(file);
  });
  return edges;
}

// Only runtime dependencies count. JSDoc type references are never loaded.
export const edges = new Map(Array.from(modules, ([file, source]) => [file, imports(source)]));
