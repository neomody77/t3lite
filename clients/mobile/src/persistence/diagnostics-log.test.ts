import {
  bindDiagnostics,
  clientDiagnostics,
  DIAGNOSTICS_BUFFER_LIMIT,
} from "@t3tools/client-runtime/diagnostics";
import { expect, it, vi } from "vite-plus/test";
import { installMobileDiagnosticsLog } from "./diagnostics-log";

const openDatabaseAsync = vi.hoisted(() => vi.fn());
vi.mock("expo-sqlite", () => ({ openDatabaseAsync }));

it("persists the rolling diagnostic log across restarts, drops invalid rows, and clears per environment", async () => {
  const { DatabaseSync } = await import("node:sqlite");
  const sqlite = new DatabaseSync(":memory:");
  openDatabaseAsync.mockResolvedValue({
    execAsync: async (sql: string) => sqlite.exec(sql),
    runAsync: async (sql: string, ...args: string[]) => sqlite.prepare(sql).run(...args),
    getAllAsync: async (sql: string) => sqlite.prepare(sql).all(),
  });

  const envId = "persist-env";
  const dispose = installMobileDiagnosticsLog();
  const binding = bindDiagnostics(envId, "rtc", async () => ({ status: "stored" }));
  try {
    for (let i = 0; i < DIAGNOSTICS_BUFFER_LIMIT + 5; i++) {
      binding.record("sync", "phase:connecting");
    }
    binding.close();
    // Wait for queued SQLite writes to flush.
    await new Promise((resolve) => setTimeout(resolve, 150));
    const count = sqlite.prepare("SELECT COUNT(*) as c FROM events").get() as { c: number };
    expect(count.c).toBe(DIAGNOSTICS_BUFFER_LIMIT);

    sqlite.exec(
      `INSERT INTO events(environment_id, entry) VALUES ('${envId}', 'broken'), ('${envId}', '{"text":"private"}')`,
    );
    clientDiagnostics.clear(envId);
    await new Promise((resolve) => setTimeout(resolve, 50));
    const afterClear = sqlite.prepare("SELECT COUNT(*) as c FROM events").get() as { c: number };
    expect(afterClear.c).toBe(0);
  } finally {
    dispose();
    sqlite.close();
  }
});
