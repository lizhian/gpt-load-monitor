// Show the current internal edges, including any uncommitted modules.
import { execFileSync } from "node:child_process";
import { edges } from "../web/tests/module-graph.js";

const packages = execFileSync("go", ["list", "-f", '{{.ImportPath}} {{join .Imports " "}}', "./..."], {
  cwd: new URL("../", import.meta.url),
  encoding: "utf8",
});
const go = new Map(packages.trim().split("\n").map(line => {
  const [name, ...imports] = line.trim().split(" ");
  return [name, imports];
}));

function print(label, graph) {
  console.log(label);
  for (const [name, imports] of graph) {
    const internal = [...imports].filter(target => graph.has(target)).sort();
    console.log(`  ${name} → ${internal.join(", ") || "∅"}`);
  }
}

print("Go", go);
print("Browser", edges);
