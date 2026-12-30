import {
  formatSendLog,
  installSendLogWriter,
  SEND_LOG_LIMIT,
  type SendLogEntry,
} from "@t3tools/client-runtime/operations/sendLog";
import type { SQLiteDatabase } from "expo-sqlite";

// Fast Refresh can replace the writer while an earlier write or clipboard operation is pending.
const store = globalThis as typeof globalThis & {
  mobileSendLog?: { tail: Promise<void>; db?: SQLiteDatabase };
};
const state = (store.mobileSendLog ??= { tail: Promise.resolve() });

async function database() {
  if (state.db) return state.db;
  const { openDatabaseAsync } = await import("expo-sqlite");
  const db = await openDatabaseAsync("send-log.sqlite");
  try {
    await db.execAsync(`
      CREATE TABLE IF NOT EXISTS events (id INTEGER PRIMARY KEY, entry TEXT NOT NULL);
      DROP TRIGGER IF EXISTS trim_events;
      CREATE TRIGGER trim_events AFTER INSERT ON events BEGIN
        DELETE FROM events WHERE id <= NEW.id - ${SEND_LOG_LIMIT};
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

export function installMobileSendLog() {
  return installSendLogWriter((entry) =>
    serialize(async (db) => {
      await db.runAsync("INSERT INTO events(entry) VALUES (?)", JSON.stringify(entry));
    }),
  );
}

export function readSendLogText() {
  return serialize(async (db) => {
    const rows = await db.getAllAsync<{ entry: string }>("SELECT entry FROM events ORDER BY id");
    const entries: SendLogEntry[] = [];
    for (const row of rows) {
      try {
        entries.push(JSON.parse(row.entry));
      } catch {
        // A malformed record must not hide the rest of the history.
      }
    }
    return formatSendLog(entries);
  });
}

export function copySendLog(copy: (text: string) => Promise<boolean>) {
  return readSendLogText().then(async (text) => {
    if (!text) return "empty" as const;
    return (await copy(text)) ? ("copied" as const) : ("failed" as const);
  });
}

export function clearSendLog() {
  return serialize(async (db) => {
    await db.runAsync("DELETE FROM events");
  });
}
