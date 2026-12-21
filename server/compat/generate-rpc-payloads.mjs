import assert from "node:assert/strict";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { Contracts as C, load, repo, Schema } from "./runtime.mjs";

const Representation = await load("effect/SchemaRepresentation");
const dialect = "https://json-schema.org/draft/2020-12/schema";
const sortEntries = (entries) => Object.fromEntries([...entries].sort(([a], [b]) => a.localeCompare(b, "en")));
const checkInfo = (check, path) => ({
  path,
  ...(check.annotations?.expected ? { expected: check.annotations.expected } : {}),
  ...(check.representation?.id || check.annotations?.representation?.id ? {
    representationId: check.representation?.id ?? check.annotations.representation.id,
  } : {}),
});

// Inspect the original runtime AST as well as the canonical wire representation. A JSON
// Schema describes accepted raw data; it cannot perform any of these decode operations.
function auditRuntime(ast) {
  const transforms = [];
  const runtimeChecks = [];
  const constructorDefaults = [];
  const runtimeDeclarations = [];
  const unsupportedDeclarations = [];
  const seen = new WeakSet();
  function inspectCheck(check, path) {
    if (check._tag === "Filter" && !check.annotations?.toJsonSchema) runtimeChecks.push(checkInfo(check, path));
    for (const [index, child] of (check.checks ?? []).entries()) inspectCheck(child, `${path}.checks[${index}]`);
  }
  function walk(node, path) {
    if (!node || seen.has(node)) return;
    seen.add(node);
    if (node._tag === "Declaration") {
      const entry = { path, representationId: node.annotations?.representation?.id ?? null,
        hasStructuralCodec: Boolean(node.encoding?.length || node.annotations?.toCodecJson || node.annotations?.toCodec) };
      runtimeDeclarations.push(entry);
      if (!entry.hasStructuralCodec) unsupportedDeclarations.push(entry);
    }
    for (const [index, value] of (node.checks ?? []).entries()) inspectCheck(value, `${path}.checks[${index}]`);
    for (const [index, value] of (node.encodingChecks ?? []).entries()) inspectCheck(value, `${path}.encodingChecks[${index}]`);
    if (node.context?.constructorDefault) constructorDefaults.push({ path });
    for (const [index, link] of (node.encoding ?? []).entries()) {
      transforms.push({ path, index, decodedNode: node._tag, encodedNode: link.to._tag });
      walk(link.to, `${path}.encoding[${index}]`);
    }
    for (const field of node.propertySignatures ?? []) walk(field.type, `${path}.properties[${JSON.stringify(String(field.name))}]`);
    for (const [index, field] of (node.indexSignatures ?? []).entries()) {
      walk(field.parameter, `${path}.index[${index}].key`);
      walk(field.type, `${path}.index[${index}].value`);
    }
    for (const [index, child] of (node.types ?? []).entries()) walk(child, `${path}.union[${index}]`);
    for (const [index, child] of (node.elements ?? []).entries()) walk(child, `${path}.tuple[${index}]`);
    for (const [index, child] of (node.rest ?? []).entries()) walk(child, `${path}.rest[${index}]`);
    for (const [index, child] of (node.typeParameters ?? []).entries()) walk(child, `${path}.typeParameters[${index}]`);
    for (const [index, child] of (node.parts ?? []).entries()) if (typeof child === "object") walk(child, `${path}.parts[${index}]`);
    if (node._tag === "Suspend") walk(node.thunk(), `${path}.suspend`);
  }
  walk(ast, "$");
  return { transforms, runtimeChecks, constructorDefaults, runtimeDeclarations, unsupportedDeclarations };
}

function instrumentRepresentation(document) {
  const droppedChecks = [];
  const approximatedChecks = [];
  const opaqueDeclarations = [];
  const unconstrainedValues = [];
  const seen = new WeakMap();
  function cloneCheck(check, path) {
    const output = { ...check };
    if (check.representation) {
      output.representation = { ...check.representation,
        ...(check.representation.schemas ? { schemas: check.representation.schemas.map((child, i) => walk(child, `${path}.schemas[${i}]`)) } : {}),
      };
    }
    if (check.annotations?.toJsonSchema) {
      const callback = check.annotations.toJsonSchema;
      output.annotations = { ...check.annotations, toJsonSchema: (input) => {
        const result = callback(input);
        if (Array.isArray(result)) approximatedChecks.push({ ...checkInfo(check, path), fragment: result[0] });
        return result;
      } };
    } else if (check._tag === "Filter") {
      droppedChecks.push(checkInfo(check, path));
    }
    if (check.checks) output.checks = check.checks.map((child, i) => cloneCheck(child, `${path}.checks[${i}]`));
    return output;
  }
  function walk(node, path) {
    if (seen.has(node)) return seen.get(node);
    const output = { ...node };
    seen.set(node, output);
    if (node._tag === "Declaration") {
      if (node.representation?.id === "effect/schema/Json") {
        unconstrainedValues.push({ path, originalType: "Schema.Json", intentional: true,
          reason: "Built-in JSON domain; every value produced by JSON.parse is already in this domain" });
      } else {
        opaqueDeclarations.push({ path, representationId: node.representation?.id ?? null });
      }
    }
    if (node._tag === "Any" || node._tag === "Unknown") unconstrainedValues.push({ path, originalType: node._tag, intentional: true });
    if (node.checks) output.checks = node.checks.map((check, i) => cloneCheck(check, `${path}.checks[${i}]`));
    if (node.propertySignatures) output.propertySignatures = node.propertySignatures.map((field) => ({
      ...field, type: walk(field.type, `${path}.properties[${JSON.stringify(String(field.name))}]`),
    }));
    if (node.indexSignatures) output.indexSignatures = node.indexSignatures.map((field, i) => ({
      parameter: walk(field.parameter, `${path}.index[${i}].key`), type: walk(field.type, `${path}.index[${i}].value`),
    }));
    if (node.elements) output.elements = node.elements.map((element, i) => ({ ...element, type: walk(element.type, `${path}.tuple[${i}]`) }));
    for (const key of ["types", "rest", "typeParameters", "parts"]) {
      if (node[key]) output[key] = node[key].map((child, i) => typeof child === "object" ? walk(child, `${path}.${key}[${i}]`) : child);
    }
    if (node.thunk) output.thunk = walk(node.thunk, `${path}.suspend`);
    if (node.content?.schema) output.content = { ...node.content, schema: walk(node.content.schema, `${path}.content.schema`) };
    return output;
  }
  const representation = walk(document.representation, "$");
  const references = Object.fromEntries(Object.entries(document.references).map(([name, value]) => [name, walk(value, `$defs[${JSON.stringify(name)}]`)]));
  return { document: { representation, references }, droppedChecks, approximatedChecks, opaqueDeclarations, unconstrainedValues };
}

function validateReferences(schema, method) {
  function walk(value) {
    if (!value || typeof value !== "object") return;
    if (typeof value.$ref === "string") {
      assert.ok(value.$ref.startsWith("#/$defs/"), `${method}: unsupported non-local reference ${value.$ref}`);
      let target = schema;
      for (const part of decodeURIComponent(value.$ref.slice(2)).split("/")) {
        target = target?.[part.replaceAll("~1", "/").replaceAll("~0", "~")];
      }
      assert.ok(target !== undefined, `${method}: missing local definition ${value.$ref}`);
    }
    for (const child of Object.values(value)) if (child && typeof child === "object") walk(child);
  }
  walk(schema);
}

export function buildPayloadArtifacts(requests = C.WsRpcGroup.requests) {
  const schemas = [];
  const audits = [];
  const failures = [];
  for (const [method, rpc] of requests) {
    try {
      const runtime = auditRuntime(rpc.payloadSchema.ast);
      assert.equal(runtime.unsupportedDeclarations.length, 0, `${method}: original opaque declarations lack a structural codec: ${JSON.stringify(runtime.unsupportedDeclarations)}`);
      const codec = Schema.toCodecJson(rpc.payloadSchema);
      const document = Schema.toJsonSchemaDocument(codec, { onExcessProperty: "ignore" });
      const audit = instrumentRepresentation(Schema.toRepresentation(codec));
      const observed = Representation.toJsonSchemaDocument(audit.document, { onExcessProperty: "ignore" });
      assert.deepEqual(observed, document, `${method}: audit instrumentation changed the generated schema`);
      assert.equal(audit.opaqueDeclarations.length, 0, `${method}: opaque declarations would become unconstrained schemas: ${JSON.stringify(audit.opaqueDeclarations)}`);
      assert.ok(Object.keys(document.schema).length > 0, `${method}: unconstrained root schema is not an acceptable fallback`);
      const schema = { $schema: dialect, ...document.schema,
        ...(Object.keys(document.definitions).length ? { $defs: document.definitions } : {}),
      };
      validateReferences(schema, method);
      schemas.push([method, schema]);
      audits.push([method, {
        conversion: "GENERATED_PRELIMINARY_SCHEMA",
        ...runtime,
        droppedChecks: audit.droppedChecks,
        approximatedChecks: audit.approximatedChecks,
        intentionallyUnconstrainedValues: audit.unconstrainedValues,
      }]);
    } catch (error) {
      failures.push({ method, error: String(error) });
    }
  }
  if (failures.length) throw new Error(`Payload JSON Schema generation failed; no fallback schemas emitted:\n${JSON.stringify(failures, null, 2)}`);
  return {
    schemas: sortEntries(schemas),
    audit: {
      schemaVersion: 1,
      source: "WsRpcGroup.requests payloadSchema -> Schema.toCodecJson -> Schema.toJsonSchemaDocument",
      methodCount: schemas.length,
      dialect,
      onExcessProperty: "ignore",
      pathCoverage: "One representative AST/representation path per shared node, per RPC method",
      limitations: [
        "Preliminary structural validation only; passing JSON Schema does not guarantee original Effect decode success.",
        "Custom decode/encode functions, defaults, alias normalization, key stripping, and post-decode checks are not performed by JSON Schema.",
        "droppedChecks have no JSON Schema callback; approximatedChecks were explicitly marked approximate by the actual Effect compiler callback.",
        "Original runtimeChecks are conservative manual-review sites; canonical lowering may enforce part of their behavior structurally.",
        "Effect string lengths use UTF-16 code units; JSON Schema uses Unicode code points. RegExp flags, JavaScript regex behavior, JSON Schema format handling and safe-integer limits need matching runtime handling.",
        "JSON Schema property checks inspect raw objects; Effect may inspect the decoded object after dropping unknown keys or applying transformations.",
        "additionalProperties:true follows Effect's default acceptance of excess keys but does not strip those keys; guards must use the correctly decoded/normalized payload.",
        "Empty Schema.Struct({}) accepts non-null JSON primitives and arrays in Effect; its generated not:{type:null} must not be replaced with a handwritten object-only rule.",
        "Intentional Unknown/Any and built-in Schema.Json values are recorded explicitly. Other opaque declarations and conversion exceptions fail generation rather than degrading to {}.",
        "Authorization, filesystem/resource existence, mutable server state and provider-specific semantics are outside these payload schemas.",
      ],
      failures: [],
      methods: sortEntries(audits),
    },
  };
}

function rootTagLiterals(schema, property) {
  const values = new Set(schema.properties?.[property]?.enum ?? []);
  if (typeof schema.properties?.[property]?.const === "string") values.add(schema.properties[property].const);
  for (const key of ["oneOf", "anyOf", "allOf"]) {
    for (const branch of schema[key] ?? []) for (const value of rootTagLiterals(branch, property)) values.add(value);
  }
  return [...values].sort();
}

export function buildSemanticSupport() {
  const inputs = new Map([
    ["accessibility", { payloadSchema: C.SnapShotAccessibility }],
    ["knownContextRecord", { payloadSchema: C.KnownComposerContextRecord }],
    ["knownContextRecordDecoded", { payloadSchema: Schema.toType(C.KnownComposerContextRecord) }],
    ["unknownContextRecord", { payloadSchema: C.UnknownContextRecord }],
    ["knownNotificationSource", { payloadSchema: Schema.Union(C.OrchestrationV2NotificationSource.members.slice(0, -1)) }],
  ]);
  const { schemas } = buildPayloadArtifacts(inputs);
  const contextKinds = rootTagLiterals(schemas.knownContextRecord, "kind");
  const notificationKinds = rootTagLiterals(schemas.knownNotificationSource, "kind");
  assert.ok(contextKinds.length && notificationKinds.length, "Source discriminator enumeration must be available");
  return { schemas, contextKinds, notificationKinds };
}

async function main() {
  const { schemas, audit } = buildPayloadArtifacts();
  const support = buildSemanticSupport();
  assert.equal(Object.keys(schemas).length, C.WsRpcGroup.requests.size);
  const target = resolve(repo, "server/internal/compat");
  await mkdir(target, { recursive: true });
  for (const [name, value] of [["rpc-payload-schemas.json", schemas], ["rpc-payload-audit.json", audit], ["rpc-payload-support.json", support]]) {
    const file = resolve(target, name);
    const content = JSON.stringify(value, null, 2) + "\n";
    if (process.argv.includes("--check")) assert.equal(await readFile(file, "utf8"), content, `${name} drifted; regenerate RPC payload schemas`);
    else await writeFile(file, content);
  }
  const methods = Object.values(audit.methods);
  const count = (field) => methods.filter((method) => method[field].length > 0).length;
  console.log(`${process.argv.includes("--check") ? "PASS" : "Generated"} ${audit.methodCount} RPC payload schemas; no unsupported methods or opaque fallbacks`);
  console.log(`Semantic audit: ${count("transforms")} methods with runtime transforms, ${count("droppedChecks")} with omitted filters, ${count("approximatedChecks")} with approximated filters, ${count("intentionallyUnconstrainedValues")} with intentional unconstrained JSON values`);
}
if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) await main();
