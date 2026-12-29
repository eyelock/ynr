import { randomBytes } from "node:crypto";
import * as fs from "node:fs";
import * as path from "node:path";

/** The limit on one service's files in a trimmed folder. */
export const DEFAULT_MAX_FOLDER_BYTES = 256 * 1024 * 1024;
export const DEFAULT_MAX_FOLDER_FILES = 50_000;

const TRIM_EVERY_MS = 60 * 60 * 1000;
// An open file unwritten this long was left by a killed writer.
const ABANDONED_MS = 7 * 24 * 60 * 60 * 1000;

/** Bounds one pass. Tests make them small. */
export interface TrimLimits {
  bytes: number;
  files: number;
  listMs: number;
  removeMs: number;
}

export const DEFAULT_TRIM_LIMITS: TrimLimits = {
  bytes: DEFAULT_MAX_FOLDER_BYTES,
  files: DEFAULT_MAX_FOLDER_FILES,
  listMs: 300,
  removeMs: 200,
};

// Without a file's owner nothing can be removed safely, so Windows trims nothing.
export const TRIM_SUPPORTED = typeof process.geteuid === "function";

/**
 * Whether the writers keep dir within the limit: a folder named local or
 * factory that is not inside runs or services. No other folder is trimmed.
 */
export function trimmedFolder(dir: string): boolean {
  const abs = path.resolve(dir);
  const base = path.basename(abs);
  const parent = path.basename(path.dirname(abs));
  return (base === "local" || base === "factory") && parent !== "runs" && parent !== "services";
}

/**
 * Matches the spool files of service: <service>-<id>-<seq>, where id is a
 * UUID, a ULID, all digits, or 16 or more hex digits. A name with another id is
 * left alone, so the service "ynr" never matches "ynr-relay-<pid>-<seq>".
 */
export function servicePattern(service: string): RegExp {
  const id =
    "(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}" +
    "|[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}|[0-9]+|[0-9a-fA-F]{16,})";
  const quoted = service.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`^${quoted}-${id}-[0-9]{6,}(?:\\.open)?\\.jsonl$`);
}

/** A regular file with one link, owned by this user. */
export function ownFile(st: fs.Stats): boolean {
  return st.isFile() && st.nlink === 1 && st.uid === process.geteuid?.();
}

interface SpoolFile {
  path: string;
  size: number;
  mtimeMs: number;
}

function young(f: SpoolFile, now: number): boolean {
  return f.path.endsWith(".open.jsonl") && now - f.mtimeMs < ABANDONED_MS;
}

function code(err: unknown): string | undefined {
  return (err as NodeJS.ErrnoException).code;
}

/**
 * Keeps one service's files in one folder within the limit. It records every
 * removal, before making it, as a line of .<service>.trim. Nothing it does
 * throws: failures are counted.
 */
export class FolderTrim {
  limits: TrimLimits = { ...DEFAULT_TRIM_LIMITS };
  now: () => number = Date.now;
  private passedAt: number | undefined;

  constructor(
    private readonly dir: string,
    private readonly service: string,
    private readonly counts: { errors: number },
  ) {}

  /** Appends one line to .<service>.trim, and reports whether it did. */
  record(pass: string, files: number, bytes: number, throughMs?: number): boolean {
    const line = JSON.stringify({
      pass,
      at: new Date(this.now()).toISOString(),
      files,
      bytes,
      ...(throughMs === undefined ? {} : { through: new Date(throughMs).toISOString() }),
    });
    const { O_WRONLY, O_CREAT, O_APPEND, O_NOFOLLOW, O_NONBLOCK } = fs.constants;
    try {
      const fd = fs.openSync(this.marker("trim"), O_WRONLY | O_CREAT | O_APPEND | O_NOFOLLOW | O_NONBLOCK, 0o644);
      try {
        fs.writeSync(fd, `${line}\n`);
      } finally {
        fs.closeSync(fd);
      }
      return true;
    } catch {
      this.counts.errors++;
      return false;
    }
  }

  /**
   * Removes one of the writer's own closed files, counted like any other
   * removal, and reports whether it is gone.
   */
  drop(file: string): boolean {
    let st: fs.Stats;
    try {
      st = fs.lstatSync(file);
    } catch (err) {
      if (code(err) === "ENOENT") return true;
      this.counts.errors++;
      return false;
    }
    if (!ownFile(st)) return false;
    const pass = passId();
    if (!this.record(pass, 1, st.size, st.mtimeMs)) return false;
    const { removed, gone } = this.remove(file);
    if (!removed) this.record(pass, 0, 0);
    return gone;
  }

  /**
   * Runs a pass when the last one, by any writer of this service, started an
   * hour or more ago. One writer runs at most one an hour, so that a pass that
   * set the time back leaves the rest to the next process.
   */
  ifDue(): void {
    try {
      const marker = this.marker("trim-at");
      const now = this.now();
      if (this.passedAt !== undefined && now - this.passedAt < TRIM_EVERY_MS) return;
      try {
        const st = fs.lstatSync(marker);
        // A time far in the future is a clock that moved, not a recent pass.
        if (!st.isFile() || Math.abs(now - st.mtimeMs) < TRIM_EVERY_MS) return;
      } catch (err) {
        if (code(err) !== "ENOENT") throw err;
      }
      if (!fs.lstatSync(this.dir).isDirectory()) return;
      // The time is set before the work, so others starting now leave it alone.
      this.setTime(marker, now);
      this.passedAt = now;
      this.pass(marker, now);
    } catch {
      this.counts.errors++;
    }
  }

  private marker(kind: string): string {
    return path.join(this.dir, `.${this.service}.${kind}`);
  }

  private setTime(marker: string, ms: number): void {
    try {
      fs.closeSync(fs.openSync(marker, "wx", 0o644));
    } catch (err) {
      if (code(err) !== "EEXIST") throw err;
    }
    const t = new Date(ms);
    fs.lutimesSync(marker, t, t);
  }

  // Removes file. It is renamed first: macOS lets two removals of one file
  // both succeed, but only one rename of it, so each is counted once.
  private remove(file: string): { removed: boolean; gone: boolean } {
    const claim = this.marker(`trim-rm-${passId()}`);
    try {
      fs.renameSync(file, claim);
    } catch (err) {
      if (code(err) === "ENOENT") return { removed: false, gone: true };
      this.counts.errors++;
      return { removed: false, gone: false };
    }
    // A claim left behind here is removed by the next listing.
    try {
      fs.unlinkSync(claim);
    } catch (err) {
      if (code(err) !== "ENOENT") this.counts.errors++;
    }
    return { removed: true, gone: true };
  }

  // This service's files; cut reports that not all were looked at. After the
  // listing time it stops if it has seen more files than the limit. If not, it
  // reads on by name alone, which is much faster than looking at each file, and
  // looks at more only when the names show the folder holds more files than the
  // limit, until it has seen that many.
  private list(): { files: SpoolFile[]; total: number; cut: boolean } {
    const files: SpoolFile[] = [];
    let total = 0;
    const name = servicePattern(this.service);
    const claim = `.${this.service}.trim-rm-`;
    const start = performance.now();
    const unseen: string[] = []; // names read after the listing time, not looked at
    let late = false;
    const add = (p: string) => {
      try {
        const st = fs.lstatSync(p);
        if (ownFile(st)) {
          files.push({ path: p, size: st.size, mtimeMs: st.mtimeMs });
          total += st.size;
        }
      } catch {
        // Gone since it was listed.
      }
    };
    const d = fs.opendirSync(this.dir, { bufferSize: 256 });
    try {
      for (let seen = 1; ; seen++) {
        const e = d.readSync();
        if (e) {
          const p = path.join(this.dir, e.name);
          if (e.name.startsWith(claim)) {
            // Left by a pass killed mid-removal, which had recorded it.
            try {
              fs.unlinkSync(p);
            } catch {
              // Gone since it was listed.
            }
          } else if (name.test(e.name)) {
            if (late) unseen.push(p);
            else add(p);
          }
          if (seen % 256 !== 0) continue;
        }
        if (late && files.length + unseen.length > this.limits.files) {
          while (unseen.length > 0 && files.length <= this.limits.files) add(unseen.pop()!);
          if (files.length > this.limits.files) return { files, total, cut: true };
        }
        if (!e) return { files, total, cut: unseen.length > 0 };
        if (!late && performance.now() - start >= this.limits.listMs) {
          // Over the byte limit is no reason to stop: the names are still needed
          // to tell whether the file limit is passed too.
          if (files.length > this.limits.files) return { files, total, cut: true };
          late = true;
        }
      }
    } finally {
      d.closeSync();
    }
  }

  // Removes the oldest files while over either limit, down to nine tenths of
  // both.
  private pass(marker: string, now: number): void {
    const lim = this.limits;
    const listed = this.list();
    let total = listed.total;
    let count = listed.files.length;
    if (total <= lim.bytes && count <= lim.files) return;
    const plan: SpoolFile[] = [];
    let planBytes = 0;
    for (const f of listed.files.sort((a, b) => a.mtimeMs - b.mtimeMs)) {
      if (total - planBytes <= lim.bytes * 0.9 && count - plan.length <= lim.files * 0.9) break;
      if (!young(f, now)) {
        plan.push(f);
        planBytes += f.size;
      }
    }
    if (plan.length === 0) return;
    const pass = passId();
    if (!this.record(pass, plan.length, planBytes, plan[plan.length - 1]!.mtimeMs)) return;
    let removed = 0;
    let removedBytes = 0;
    let through: number | undefined;
    // Over the file limit, a pass removes this many before the time stops it,
    // so that a slow machine still gets under the limit in a set number of
    // passes.
    const atLeast = count > lim.files ? Math.floor(lim.files / 50) : 0;
    const start = performance.now();
    for (const f of plan) {
      if (removed >= atLeast && performance.now() - start >= lim.removeMs) break;
      // Looked at again: a quiet writer may have written since.
      let st: fs.Stats;
      try {
        st = fs.lstatSync(f.path);
      } catch (err) {
        if (code(err) === "ENOENT") {
          total -= f.size;
          count--;
        }
        continue;
      }
      if (!ownFile(st) || young({ path: f.path, size: st.size, mtimeMs: st.mtimeMs }, now)) continue;
      const r = this.remove(f.path);
      if (r.gone) {
        total -= f.size;
        count--;
      }
      if (r.removed) {
        removed++;
        removedBytes += st.size;
        through = st.mtimeMs;
      }
    }
    if (removed !== plan.length || removedBytes !== planBytes) this.record(pass, removed, removedBytes, through);
    // Still over (or not all seen): the next process goes on.
    if (removed > 0 && (listed.cut || total > lim.bytes || count > lim.files)) {
      this.setTime(marker, now - TRIM_EVERY_MS);
    }
  }
}

function passId(): string {
  return randomBytes(8).toString("hex");
}
