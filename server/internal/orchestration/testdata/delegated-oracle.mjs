import * as NodeAssert from "node:assert/strict";
import * as NodeFS from "node:fs";
import * as NodeModule from "node:module";
import * as NodePath from "node:path";
import * as C from "../../../../packages/contracts/src/index.ts";

const require = NodeModule.createRequire(NodePath.resolve("package.json"));
const S = await import(require.resolve("effect/Schema"));
const input = JSON.parse(NodeFS.readFileSync(0, "utf8"));
const decode = (schema) => S.decodeUnknownSync(S.toCodecJson(schema));
const decodeProjection = decode(C.OrchestrationV2ThreadProjection);
const decodeShell = decode(C.OrchestrationV2ThreadShell);

for (const [name, payload] of Object.entries(input.projections)) {
  const decoded = decodeProjection(payload);
  NodeAssert.ok(decoded.thread.id, `${name}: missing thread.id`);
  if (name.startsWith("parent")) {
    NodeAssert.equal(decoded.subagents.length, 1, `${name}: expected 1 subagent`);
    NodeAssert.equal(decoded.subagents[0].origin, "app_owned", `${name}: origin must be app_owned`);
    const cards = decoded.turnItems.filter((item) => item.type === "subagent");
    NodeAssert.equal(cards.length, 1, `${name}: expected 1 subagent card`);
    NodeAssert.equal(cards[0].origin, "app_owned", `${name}: card origin must be app_owned`);
  }
}

for (const [name, payload] of Object.entries(input.shells)) {
  const decoded = decodeShell(payload);
  NodeAssert.ok(decoded.id, `${name}: missing shell.id`);
}
