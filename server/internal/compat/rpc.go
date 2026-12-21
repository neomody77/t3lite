package compat

import (
	_ "embed"
	"encoding/json"
)

//go:embed rpc-scopes.json
var rpcScopesJSON []byte

//go:embed rpc-methods.json
var rpcMethodsJSON []byte

// RPCMethod describes the actual Effect RPC declaration, including whether chunks are streamed.
type RPCMethod struct {
	Kind   string `json:"kind"`
	Stream bool   `json:"stream"`
}

// RPCScopes returns the exact static RPC_REQUIRED_SCOPES table from the existing server.
// Payload-dependent guards must still be applied separately.
func RPCScopes() map[string]string {
	var scopes map[string]string
	if err := json.Unmarshal(rpcScopesJSON, &scopes); err != nil {
		panic("invalid embedded RPC scope metadata: " + err.Error())
	}
	return scopes
}

// RPCMethods returns every method in WsRpcGroup, with fresh caller-owned metadata.
func RPCMethods() map[string]RPCMethod {
	var methods map[string]RPCMethod
	if err := json.Unmarshal(rpcMethodsJSON, &methods); err != nil {
		panic("invalid embedded RPC method metadata: " + err.Error())
	}
	return methods
}
