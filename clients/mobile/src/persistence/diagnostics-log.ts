import {
  DIAGNOSTICS_BUFFER_LIMIT,
  installDiagnosticsStore,
  selectStoredDiagnosticEntry,
  type StoredDiagnosticEntry,
} from "@t3tools/client-runtime/diagnostics";
import type { SQLiteDatabase } from "expo-sqlite";

// Fast Refresh can replace the store while an earlier write, load, or clear is pending.
const store = globalThis as typeof globalThis & {
  mobileDiagnosticsLog?: { tail: Promise<void>; db?: SQLiteDatabase };
};
const state = (store.mobileDiagnosticsLog ??= { tail: Promise.resolve() });

async function database() {
  if (state.db) return state.db;
  const { openDatabaseAsync } = await import("expo-sqlite");
  const db = await openDatabaseAsync("diagnostics-log.sqlite");
  try {
    await db.execAsync(`
      CREATE TABLE IF NOT EXISTS events (
        id INTEGER PRIMARY KEY,
        environment_id TEXT NOT NULL,
        entry TEXT NOT NULL
      );
      CREATE INDEX IF NOT EXISTS events_environment_idx ON events(environment_id, id);
      DROP TRIGGER IF EXISTS trim_diagnostic_events;
      CREATE TRIGGER trim_diagnostic_events AFTER INSERT ON events BEGIN
        DELETE FROM events WHERE id <= NEW.id - ${DIAGNOSTICS_BUFFER_LIMIT};
      END;
    `);
    state.db = db;
    return db;
  } catch (error) {
    await db.closeAsync();
    throw error;
  }
}

function serialize<T>(operation: (db: SQLiteDatabase) => Promise<T>) {
  const pending = state.tail.then(database).then(operation);
  state.tail = pending.then(
    () => {},
    () => {},
  );
  return pending;
}

export function installMobileDiagnosticsLog() {
  return installDiagnosticsStore({
    load: () =>
      serialize(async (db) => {
        const rows = await db.getAllAsync<{ entry: string }>(
          "SELECT entry FROM events ORDER BY id",
        );
        const entries: StoredDiagnosticEntry[] = [];
        for (const row of rows) {
          try {
            const clean = selectStoredDiagnosticEntry(JSON.parse(row.entry));
            if (clean) entries.push(clean);
          } catch {
            // A malformed record must not hide the rest of the history.
          }
        }
        return entries;
      }),
    append: (entry) =>
      serialize(async (db) => {
        const clean = selectStoredDiagnosticEntry(entry);
        if (!clean) return;
        await db.runAsync(
          "INSERT INTO events(environment_id, entry) VALUES (?, ?)",
          clean.environmentId,
          JSON.stringify(clean),
        );
      }),
    clear: (environmentId) =>
      serialize(async (db) => {
        await db.runAsync("DELETE FROM events WHERE environment_id = ?", environmentId);
      }),
  });
}
