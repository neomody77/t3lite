# Local RPC transport diagnostics

Start the existing `t3lite server` command with `T3LITE_TRANSPORT_DEBUG=1` in its environment. Keep stderr local. Remove the variable and restart to disable logging. No client change is required.

Send a message and find the `message.dispatch` JSON event on stderr. Match `connection` across `connect`, `activity` and `disconnect`. The random ID lasts for one authenticated connection. Dispatch counts attempts after RPC validation and permission checks. It does not confirm delivery. Bursts can share an event. Activity samples run every two seconds when counters change. `rpc_read_bytes` and `rpc_written_bytes` count cumulative RPC payload bytes from the server perspective, including RPC control messages and excluding transport overhead.

`message.receipt` counts successful dispatch results (`message_receipts`), including a previously committed receipt returned for the same command. For ordinary messages and Steer, the server returns the committed sequence without waiting for the provider. This is not a count of unique messages or proof the client received the response. The client must match the RPC response to its original command; a dropped response is an unknown outcome, not a reason to create a new command ID.

- `ws` identifies the ordinary WebSocket listener.
- `rtc_rpc_8890` identifies browser RTC RPC. This event cannot distinguish ICE candidates.
- `tailcat_ws` identifies the native listener. Standalone `server` or `serve` can sample the bound peer throughout the connection.

In `master` mode, set the same variable on the master and restart it. On `connect` only, `tailcat.master_accept_path` reports the outbound selection sampled immediately after native accept, before worker handoff and HTTP authentication. The private descriptor marker carries only `direct`, `peer_relay` or `unknown`. Missing, conflicting or relay-only evidence yields `unknown`. Older masters yield `unknown` and older workers omit the field. The worker has no live peer probe, so `selected_path` remains `unknown` and zero peer deltas mean unavailable. Match the connection ID to later events, but the path may have changed by then.

`selected_path` reflects the server's current outbound selection. `direct` and `peer_relay` come from the bound peer's endpoint status. `derp_inferred` requires two consecutive relay-only samples with both RPC writes and peer TX growth. Discovery probes can coexist with relay use. `relay_available` alone cannot establish relay use. Missing or ambiguous evidence yields `unknown`.

Peer RX/TX deltas cover all traffic for that peer between samples. They can include unrelated connections. Use `message.dispatch` and RPC counters to identify application activity. These observations cannot prove the route of an individual packet or the phone's radio type.
