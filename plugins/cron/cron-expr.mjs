const MONTH_NAMES = {
  JAN: 1,
  FEB: 2,
  MAR: 3,
  APR: 4,
  MAY: 5,
  JUN: 6,
  JUL: 7,
  AUG: 8,
  SEP: 9,
  OCT: 10,
  NOV: 11,
  DEC: 12,
};

const DOW_NAMES = {
  SUN: 0,
  MON: 1,
  TUE: 2,
  WED: 3,
  THU: 4,
  FRI: 5,
  SAT: 6,
};

const MACROS = {
  "@hourly": "0 * * * *",
  "@daily": "0 0 * * *",
  "@midnight": "0 0 * * *",
  "@weekly": "0 0 * * 0",
  "@monthly": "0 0 1 * *",
  "@yearly": "0 0 1 1 *",
  "@annually": "0 0 1 1 *",
};

const MIN_EVERY_SECONDS = 10;

const formatterCache = new Map();

function getFormatter(timezone) {
  const key = timezone || "__local__";
  if (formatterCache.has(key)) return formatterCache.get(key);
  const opts = {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    weekday: "short",
    hourCycle: "h23",
  };
  if (timezone) {
    opts.timeZone = timezone;
  }
  const fmt = new Intl.DateTimeFormat("en-US", opts);
  formatterCache.set(key, fmt);
  return fmt;
}

export function validateTimezone(timezone) {
  const tz = typeof timezone === "string" ? timezone.trim() : "";
  if (!tz) return "";
  try {
    getFormatter(tz);
    return tz;
  } catch {
    throw new Error(`Invalid timezone: ${tz}`);
  }
}

export function decomposeDate(date, timezone) {
  const fmt = getFormatter(timezone);
  const parts = fmt.formatToParts(date);
  const map = Object.create(null);
  for (const part of parts) {
    if (part.type !== "literal") map[part.type] = part.value;
  }
  const weekdayKey = String(map.weekday || "").slice(0, 3).toUpperCase();
  const hour = Number.parseInt(map.hour, 10) % 24;
  return {
    year: Number.parseInt(map.year, 10),
    month: Number.parseInt(map.month, 10),
    day: Number.parseInt(map.day, 10),
    hour,
    minute: Number.parseInt(map.minute, 10),
    second: Number.parseInt(map.second, 10),
    dow: DOW_NAMES[weekdayKey] ?? date.getDay(),
  };
}

export function minuteBucketKey(date, timezone) {
  const d = decomposeDate(date, timezone);
  const pad = (n) => String(n).padStart(2, "0");
  return `${d.year}-${pad(d.month)}-${pad(d.day)}T${pad(d.hour)}:${pad(d.minute)}`;
}

function parseTokenValue(raw, min, max, names, isDow) {
  const upper = raw.toUpperCase();
  let n;
  if (names && Object.prototype.hasOwnProperty.call(names, upper)) {
    n = names[upper];
  } else if (/^\d+$/.test(upper)) {
    n = Number.parseInt(upper, 10);
  } else {
    throw new Error(`Invalid cron token: "${raw}"`);
  }
  if (isDow && n === 7) n = 0;
  if (n < min || n > max) {
    throw new Error(`Cron value "${raw}" out of range [${min}..${max}]`);
  }
  return n;
}

function parseField(field, min, max, names, isDow) {
  const trimmed = String(field).trim();
  if (!trimmed) throw new Error("Empty cron field");
  const isWildcard = trimmed === "*";
  const values = new Set();
  const segments = trimmed.split(",");
  for (const seg of segments) {
    const piece = seg.trim();
    if (!piece) throw new Error(`Invalid cron segment in "${trimmed}"`);
    const [rangePart, stepPart, extra] = piece.split("/");
    if (extra !== undefined) throw new Error(`Invalid step syntax in "${piece}"`);
    let step = 1;
    if (stepPart !== undefined) {
      if (!/^\d+$/.test(stepPart)) throw new Error(`Invalid step "${stepPart}"`);
      step = Number.parseInt(stepPart, 10);
      if (step <= 0) throw new Error(`Step must be > 0 in "${piece}"`);
    }
    let start;
    let end;
    if (rangePart === "*") {
      start = min;
      end = max;
    } else if (rangePart.includes("-")) {
      const [loStr, hiStr, dashExtra] = rangePart.split("-");
      if (dashExtra !== undefined) throw new Error(`Invalid range "${rangePart}"`);
      start = parseTokenValue(loStr, min, max, names, isDow);
      end = parseTokenValue(hiStr, min, max, names, isDow);
      if (isDow && hiStr.trim() === "7") end = 7;
      if (start > end) {
        throw new Error(`Range start > end in "${rangePart}"`);
      }
    } else {
      start = parseTokenValue(rangePart, min, max, names, isDow);
      end = stepPart !== undefined ? max : start;
    }
    for (let v = start; v <= end; v += step) {
      values.add(isDow && v === 7 ? 0 : v);
    }
  }
  if (values.size === 0) {
    throw new Error(`Cron field "${trimmed}" matched no values`);
  }
  return { values, wildcard: isWildcard };
}

export function parseSchedule(expr, timezone = "") {
  const raw = typeof expr === "string" ? expr.trim() : "";
  if (!raw) throw new Error("Schedule expression is required");
  const tz = validateTimezone(timezone);
  const lower = raw.toLowerCase();

  if (lower.startsWith("@every")) {
    const m = lower.match(/^@every\s+(\d+)\s*(s|sec|secs|second|seconds|m|min|mins|minute|minutes|h|hr|hrs|hour|hours|d|day|days)$/);
    if (!m) {
      throw new Error(`Invalid @every expression "${raw}" (example: @every 15m, @every 30s)`);
    }
    const amount = Number.parseInt(m[1], 10);
    const unit = m[2][0];
    const mult = unit === "s" ? 1 : unit === "m" ? 60 : unit === "h" ? 3600 : 86400;
    const seconds = amount * mult;
    if (seconds < MIN_EVERY_SECONDS) {
      throw new Error(`@every interval must be at least ${MIN_EVERY_SECONDS}s`);
    }
    return {
      kind: "every",
      expression: raw,
      timezone: tz,
      intervalMs: seconds * 1000,
    };
  }

  const expanded = Object.prototype.hasOwnProperty.call(MACROS, lower) ? MACROS[lower] : raw;
  const parts = expanded.split(/\s+/);
  if (parts.length !== 5) {
    throw new Error(
      `Expected 5-field cron expression (min hour dom month dow) or macro (@hourly/@daily/@weekly/@every), got "${raw}"`,
    );
  }
  return {
    kind: "cron",
    expression: raw,
    timezone: tz,
    minute: parseField(parts[0], 0, 59, null, false),
    hour: parseField(parts[1], 0, 23, null, false),
    dom: parseField(parts[2], 1, 31, null, false),
    month: parseField(parts[3], 1, 12, MONTH_NAMES, false),
    dow: parseField(parts[4], 0, 7, DOW_NAMES, true),
  };
}

export function matchesDate(parsed, date, timezone) {
  if (parsed.kind !== "cron") return false;
  const tz = timezone !== undefined ? timezone : parsed.timezone;
  const d = decomposeDate(date, tz);
  if (!parsed.month.values.has(d.month)) return false;
  if (!parsed.hour.values.has(d.hour)) return false;
  if (!parsed.minute.values.has(d.minute)) return false;
  const domMatch = parsed.dom.values.has(d.day);
  const dowMatch = parsed.dow.values.has(d.dow);
  // Vixie cron semantics: when both dom and dow are restricted, match if either matches.
  if (!parsed.dom.wildcard && !parsed.dow.wildcard) {
    return domMatch || dowMatch;
  }
  return domMatch && dowMatch;
}

export function nextRuns(expr, count = 5, fromDate = new Date(), timezone = "") {
  const parsed = typeof expr === "string" ? parseSchedule(expr, timezone) : expr;
  const limit = Math.max(1, Math.min(20, Number(count) || 5));
  const out = [];
  if (parsed.kind === "every") {
    let ts = fromDate.getTime() + parsed.intervalMs;
    for (let i = 0; i < limit; i++) {
      out.push(new Date(ts).toISOString());
      ts += parsed.intervalMs;
    }
    return out;
  }
  // Start at the next whole minute strictly after fromDate.
  const cursor = new Date(fromDate.getTime());
  cursor.setSeconds(0, 0);
  cursor.setMinutes(cursor.getMinutes() + 1);
  const maxIterations = 60 * 24 * 366 * 2;
  let steps = 0;
  while (out.length < limit && steps < maxIterations) {
    steps++;
    const d = decomposeDate(cursor, parsed.timezone);
    if (!parsed.month.values.has(d.month)) {
      cursor.setUTCHours(cursor.getUTCHours() + 1);
      continue;
    }
    const domMatch = parsed.dom.values.has(d.day);
    const dowMatch = parsed.dow.values.has(d.dow);
    const dayOk =
      !parsed.dom.wildcard && !parsed.dow.wildcard ? domMatch || dowMatch : domMatch && dowMatch;
    if (!dayOk) {
      cursor.setUTCMinutes(cursor.getUTCMinutes() + (60 - d.minute));
      continue;
    }
    if (!parsed.hour.values.has(d.hour)) {
      cursor.setUTCMinutes(cursor.getUTCMinutes() + (60 - d.minute));
      continue;
    }
    if (parsed.minute.values.has(d.minute)) {
      out.push(cursor.toISOString());
    }
    cursor.setUTCMinutes(cursor.getUTCMinutes() + 1);
  }
  return out;
}

export function describeSchedule(expr) {
  const raw = typeof expr === "string" ? expr.trim() : "";
  const lower = raw.toLowerCase();
  if (lower === "@hourly") return "Every hour at :00";
  if (lower === "@daily" || lower === "@midnight") return "Every day at 00:00";
  if (lower === "@weekly") return "Every Sunday at 00:00";
  if (lower === "@monthly") return "Monthly on day 1 at 00:00";
  if (lower === "@yearly" || lower === "@annually") return "Yearly on Jan 1 at 00:00";
  if (lower.startsWith("@every")) {
    return `Every ${raw.slice(6).trim()}`;
  }
  if (raw === "* * * * *") return "Every minute";
  const stepMin = raw.match(/^\*\/(\d+)\s+\*\s+\*\s+\*\s+\*$/);
  if (stepMin) return `Every ${stepMin[1]} minutes`;
  const hourly = raw.match(/^(\d+)\s+\*\s+\*\s+\*\s+\*$/);
  if (hourly) return `Hourly at :${hourly[1].padStart(2, "0")}`;
  const daily = raw.match(/^(\d+)\s+(\d+)\s+\*\s+\*\s+\*$/);
  if (daily) return `Daily at ${daily[2].padStart(2, "0")}:${daily[1].padStart(2, "0")}`;
  const weekdays = raw.match(/^(\d+)\s+(\d+)\s+\*\s+\*\s+1-5$/);
  if (weekdays) return `Weekdays at ${weekdays[2].padStart(2, "0")}:${weekdays[1].padStart(2, "0")}`;
  return `Cron: ${raw}`;
}
