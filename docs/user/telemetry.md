# Diagnostics and privacy

This fork does not send product analytics, client or relay traces, mobile crash reports, or
background diagnostic and log uploads. Legacy telemetry environment variables and saved export
endpoints do not enable these uploads. The server does not report client activity on the clients'
behalf.

Diagnostic logs and traces can still be recorded locally. You can inspect or copy them when you
choose to troubleshoot a problem. Agent feedback cards and saved reports remain local; their
upstream delivery transport is disabled too.

The mobile app does not check for Expo updates at launch or when returning to the foreground,
and the desktop app does not poll for updates. Install a rebuilt mobile app to receive changes to
native modules or native configuration. Desktop updates explicitly requested by the user remain
available.

Connecting to an environment still sends the authentication, requests, and synchronization data
needed to use it. Client surface, app version, and connection method remain available to that
environment for compatibility and connection handling. Analytics account and device identifiers,
device model and OS version, and browser statistics are omitted from connection query parameters.
Model services, remote environments, and features you explicitly request can still use the network.

Host-side publishing of agent activity for mobile notifications is a separate feature. To stop
sending activity to a relay, turn off **Publish agent activity** under **Settings > Sharing & access**
on the host. This fork's changes to diagnostics do not establish that the app generates no network
traffic.
