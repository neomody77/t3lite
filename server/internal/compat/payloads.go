package compat

import (
	_ "embed"
	"encoding/json"
)

//go:embed rpc-payload-schemas.json
var rpcPayloadSchemasJSON []byte

//go:embed rpc-payload-audit.json
var rpcPayloadAuditJSON []byte

//go:embed rpc-payload-support.json
var rpcPayloadSupportJSON []byte

// RPCPayloadSchemas returns independent Draft 2020-12 schemas keyed by exact RPC name.
// Each value contains its own $defs. These are preliminary wire-shape validators;
// they do not execute Effect transformations, omitted checks or authorization.
func RPCPayloadSchemas() map[string]json.RawMessage {
	var schemas map[string]json.RawMessage
	if err := json.Unmarshal(rpcPayloadSchemasJSON, &schemas); err != nil {
		panic("invalid embedded RPC payload schemas: " + err.Error())
	}
	return schemas
}

// RPCPayloadSchemasJSON returns a copy of the complete schema map.
func RPCPayloadSchemasJSON() []byte {
	return append([]byte(nil), rpcPayloadSchemasJSON...)
}

// RPCPayloadAuditJSON describes method-specific transforms, omitted filters and approximations.
func RPCPayloadAuditJSON() []byte {
	return append([]byte(nil), rpcPayloadAuditJSON...)
}

// RPCPayloadSupportJSON contains generated schemas and discriminants used by semantic checks.
func RPCPayloadSupportJSON() []byte {
	return append([]byte(nil), rpcPayloadSupportJSON...)
}
