# Product analytics

This fork disables analytics delivery at its implementation boundary. `AnalyticsService` neither
collects events nor creates an installation identity, buffers a batch, or starts a delivery worker.
It returns `false` from `record`, including for callers in connected-client handlers. Environment
variables and managed policy cannot enable it.

Client, relay, desktop, and server diagnostic exporters are also disabled at their initialization
boundaries. Retain local logs and traces for troubleshooting without installing remote exporters.
Do not restore an exporter based on legacy build variables or persisted upstream settings.

Feedback still uses its existing local store and approval cards. Its upstream transport used
`AnalyticsService`, so feedback stays local as well. A future explicit feedback transport would
need a separate decision about the destination and exactly what the user chooses to send.

Authentication and environment synchronization are independent of analytics. Compatibility
metadata needed for those flows may remain, but connection setup must not read or forward
analytics account/device identities or hardware/browser fingerprint dimensions.
