import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import {
  closeSync,
  existsSync,
  ftruncateSync,
  linkSync,
  lstatSync,
  mkdirSync,
  openSync,
  readFileSync,
  rmSync,
  symlinkSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { DEFAULT_MAX_FOLDER_BYTES, SpoolWriter } from "../dist/index.js";
import { servicePattern, trimmedFolder } from "../dist/trim.js";
import { files, lines, tempDir } from "./helpers.mjs";

const posix = { skip: process.platform === "win32" };
const UUID = "3f2c1b9a-7d4e-4c1b-9a2f-0123456789ab";
const ULID = "01JF8ZK3M5Q7R9S1T2V3W4X5Y6";
const HEX = "0123456789abcdef";
const HOUR = 3600_000;
const enc = new TextEncoder();
const x39 = enc.encode("x".repeat(39));

function spoolDir(...parts) {
  const dir = join(tempDir(), ...parts);
  mkdirSync(dir, { recursive: true });
  return dir;
}

// A file of size bytes, last written ageMs ago.
function put(dir, name, size, ageMs) {
  const p = join(dir, name);
  const fd = openSync(p, "w");
  ftruncateSync(fd, size);
  closeSync(fd);
  const t = new Date(Date.now() - ageMs);
  utimesSync(p, t, t);
  return p;
}

const old = (service, id, n) => `${service}-${id}-${String(n).padStart(6, "0")}.jsonl`;

function matching(dir, service) {
  const names = files(dir).filter((f) => servicePattern(service).test(f));
  return { count: names.length, bytes: names.reduce((n, f) => n + lstatSync(join(dir, f)).size, 0) };
}

// .<service>.trim as a reader takes it: the last line of each pass, added up.
function removed(dir, service) {
  const last = new Map();
  const file = join(dir, `.${service}.trim`);
  if (existsSync(file)) {
    for (const l of readFileSync(file, "utf8").split("\n").filter(Boolean)) {
      const r = JSON.parse(l);
      assert.ok(r.pass && r.at);
      last.set(r.pass, r);
    }
  }
  const out = { passes: last.size, files: 0, bytes: 0, through: "" };
  for (const r of last.values()) {
    out.files += r.files;
    out.bytes += r.bytes;
    if ((r.through ?? "") > out.through) out.through = r.through;
  }
  return out;
}

const limits = (bytes, files, listMs = 60_000, removeMs = 60_000) => ({ bytes, files, listMs, removeMs });

function writer(dir, service, lim, opts = {}) {
  const w = new SpoolWriter({ dir, service, instanceId: UUID, ...opts });
  if (lim && w.trim) w.trim.limits = lim;
  return w;
}

async function writeAndClose(dir, service, lim) {
  const w = writer(dir, service, lim);
  w.writeLine(x39, 1);
  await w.close();
  return w;
}

const markerAge = (dir, service) => Date.now() - lstatSync(join(dir, `.${service}.trim-at`)).mtimeMs;

test("only local and factory outside runs and services are trimmed", posix, async () => {
  for (const [parts, want] of [
    [["spool", "local"], true],
    [["spool", "factory"], true],
    [["spool", "runs", "local"], false],
    [["spool", "services", "factory"], false],
    [["spool", "runs", "01J9"], false],
    [["ynr", "spool"], false],
  ]) {
    const dir = spoolDir(...parts);
    assert.equal(trimmedFolder(dir), want);
    const p = put(dir, old("ynm", UUID, 90), 100, HOUR);
    const w = await writeAndClose(dir, "ynm", limits(10, 100));
    assert.equal(!existsSync(p), want, parts.join("/"));
    assert.deepEqual(w.stats(), { dropped: 0, errors: 0 });
  }
});

test("only this service's own files are removed", posix, async () => {
  const dir = spoolDir("local");
  const day = 24 * HOUR;
  const remove = [
    put(dir, old("ynr", UUID, 90), 100, HOUR),
    put(dir, old("ynr", ULID, 90), 100, HOUR),
    put(dir, old("ynr", "4182", 90), 100, HOUR),
    put(dir, old("ynr", HEX, 90), 100, HOUR),
    put(dir, `ynr-${HEX}-000091.open.jsonl`, 100, 8 * day),
  ];
  const keep = [
    put(dir, old("ynr-relay", "123", 90), 100, HOUR),
    put(dir, old("ynm", UUID, 90), 100, HOUR),
    put(dir, old("ynr", "my-host", 90), 100, HOUR),
    put(dir, old("ynr", "abc123", 90), 100, HOUR),
    put(dir, `ynr-${HEX}-000092.open.jsonl`, 100, 6 * day),
  ];
  const linked = put(dir, old("ynr", UUID, 93), 100, HOUR);
  linkSync(linked, join(tempDir(), "second"));
  const target = put(tempDir(), "target", 100, HOUR);
  const link = join(dir, old("ynr", UUID, 94));
  symlinkSync(target, link);
  await writeAndClose(dir, "ynr", limits(10, 100));
  for (const p of remove) assert.equal(existsSync(p), false, p);
  for (const p of [...keep, linked, link, target]) assert.equal(existsSync(p), true, p);
});

for (const tt of [
  { name: "over the bytes", lim: limits(1040, 1000), left: 8 },
  { name: "over the files", lim: limits(1 << 20, 10), left: 8 },
]) {
  test(`oldest removed down to nine tenths, and counted: ${tt.name}`, posix, async () => {
    const dir = spoolDir("local");
    const paths = Array.from({ length: 20 }, (_, i) => put(dir, old("ynm", UUID, i + 10), 100, (40 - i) * HOUR));
    const newestRemoved = lstatSync(paths[19 - tt.left]).mtimeMs;
    await writeAndClose(dir, "ynm", tt.lim);
    paths.forEach((p, i) => assert.equal(existsSync(p), i >= 20 - tt.left, `file ${i}`));
    const n = 20 - tt.left;
    assert.deepEqual(removed(dir, "ynm"), {
      passes: 1,
      files: n,
      bytes: n * 100,
      through: new Date(newestRemoved).toISOString(),
    });
  });
}

test("a pass runs at most once an hour, and after a write once it has passed", posix, async () => {
  const dir = spoolDir("local");
  let now = Date.now();
  const w = writer(dir, "ynm", limits(100, 100));
  w.trim.now = () => now;
  w.writeLine(x39, 1);
  const p = put(dir, old("ynm", UUID, 90), 500, HOUR);
  now += 59 * 60_000;
  w.writeLine(x39, 1);
  assert.equal(existsSync(p), true);
  now += 2 * 60_000;
  w.writeLine(x39, 1);
  assert.equal(existsSync(p), false);
  await w.close();
  // Another service has its own hour.
  const q = put(dir, old("ynh", UUID, 90), 500, HOUR);
  await writeAndClose(dir, "ynh", limits(100, 100));
  assert.equal(existsSync(q), false);
});

test("a removal cut short records the truth", posix, async () => {
  const dir = spoolDir("local");
  for (let i = 0; i < 5; i++) put(dir, old("ynm", UUID, i + 10), 100, HOUR);
  await writeAndClose(dir, "ynm", limits(100, 100, 60_000, 0));
  assert.deepEqual(removed(dir, "ynm"), { passes: 1, files: 0, bytes: 0, through: "" });
  assert.equal(matching(dir, "ynm").count, 6);
  assert.ok(markerAge(dir, "ynm") < 60_000);
});

for (const tt of [
  { name: "already over", bytes: 100, goOn: true },
  { name: "not over in what was seen", bytes: 1 << 30, goOn: false },
]) {
  test(`a listing cut short, ${tt.name}`, posix, async () => {
    const dir = spoolDir("local");
    for (let i = 0; i < 356; i++) put(dir, old("ynm", UUID, i + 10), 10, HOUR);
    // One process runs one pass: its later writes and close leave the rest to
    // the next one.
    const w = writer(dir, "ynm", limits(tt.bytes, 1 << 20, 0));
    w.writeLine(x39, 1);
    w.writeLine(x39, 1);
    await w.close();
    const n = removed(dir, "ynm").files;
    assert.equal(n > 0, tt.goOn);
    assert.ok(n <= 256);
    assert.equal(markerAge(dir, "ynm") >= HOUR, tt.goOn);
    if (tt.goOn) {
      await writeAndClose(dir, "ynm", limits(tt.bytes, 1 << 20));
      assert.equal(removed(dir, "ynm").passes, 2);
    }
  });
}

// A machine too slow to look at more than one batch of files, or to remove any,
// still gets a folder under its file limit, in a set number of passes.
for (const [name, bytes] of [
  ["over files", 1 << 30],
  ["over files and bytes", 1000],
]) {
  test(`a slow machine still keeps the file limit: ${name}`, posix, async () => {
    const dir = spoolDir("local");
    const count = 1200;
    const limit = 500;
    for (let i = 0; i < count; i++) put(dir, old("ynm", UUID, i + 10), 10, HOUR);
    // Each pass over the file limit removes at least limit/50 files.
    const passes = Math.floor((count - limit + limit / 50) / (limit / 50));
    for (let i = 0; i < passes; i++) await writeAndClose(dir, "ynm", limits(bytes, limit, 0, 0));
    const left = matching(dir, "ynm").count;
    assert.ok(left <= limit, `${left} files after ${passes} passes`);
  });
}

test("a killed pass over-reports, and a claim it left is removed", posix, async () => {
  const dir = spoolDir("local");
  const p = put(dir, old("ynm", UUID, 90), 500, 2 * HOUR);
  const claim = put(dir, ".ynm.trim-rm-0123456789abcdef", 500, HOUR);
  writer(dir, "ynm").trim.record("dead", 1, 500, Date.now() - 2 * HOUR);
  await writeAndClose(dir, "ynm", limits(100, 100));
  assert.equal(existsSync(p), false);
  assert.equal(existsSync(claim), false);
  const r = removed(dir, "ynm");
  assert.deepEqual([r.passes, r.files, r.bytes], [2, 2, 1000]);
});

test("two passes at once count each removal once", posix, async () => {
  const script = fileURLToPath(new URL("two-passes.mjs", import.meta.url));
  for (let round = 0; round < 5; round++) {
    const dir = spoolDir("local");
    for (let i = 0; i < 100; i++) put(dir, old("ynm", UUID, i + 10), 100, HOUR);
    const go = join(tempDir(), "go");
    const children = [0, 1].map(() => spawn(process.execPath, [script, dir, go], { stdio: ["ignore", "pipe", "inherit"] }));
    const exited = children.map((c) => new Promise((resolve) => c.on("exit", resolve)));
    await Promise.all(children.map((c) => new Promise((resolve) => c.stdout.once("data", resolve))));
    writeFileSync(go, "");
    assert.deepEqual(await Promise.all(exited), [0, 0]);
    const left = matching(dir, "ynm").count;
    const r = removed(dir, "ynm");
    assert.equal(left, 9);
    assert.deepEqual([r.files, r.bytes], [91, 9100]);
  }
});

test("a live file removed: the line is written again into the next", posix, async () => {
  const dir = spoolDir("local");
  const w = writer(dir, "s");
  w.writeLine(enc.encode('{"n":1}'), 1);
  rmSync(join(dir, `s-${UUID}-000001.open.jsonl`));
  w.writeLine(enc.encode('{"n":2}'), 1);
  assert.deepEqual(lines(dir).filter((l) => l.n), [{ n: 2 }]);
  rmSync(join(dir, `s-${UUID}-000002.open.jsonl`));
  await w.close();
  assert.deepEqual(w.stats(), { dropped: 0, errors: 0 });
});

test("at its cap a writer removes its own oldest closed file", posix, async () => {
  const dir = spoolDir("local");
  const w = writer(dir, "s", undefined, { maxFileBytes: 40, maxBytes: 80 });
  for (let i = 0; i < 5; i++) w.writeLine(x39, 1);
  await w.close();
  assert.deepEqual(w.stats(), { dropped: 0, errors: 0 });
  assert.deepEqual(
    files(dir).filter((f) => !f.startsWith(".")),
    [`s-${UUID}-000004.jsonl`, `s-${UUID}-000005.jsonl`],
  );
  const r = removed(dir, "s");
  assert.deepEqual([r.passes, r.files, r.bytes], [3, 3, 120]);
});

test("without a record nothing is removed, and nothing throws", posix, async () => {
  const dir = spoolDir("local");
  const p = put(dir, old("ynm", UUID, 90), 500, HOUR);
  mkdirSync(join(dir, ".ynm.trim"));
  const w = await writeAndClose(dir, "ynm", limits(100, 100));
  assert.equal(existsSync(p), true);
  assert.ok(w.stats().errors > 0);
  assert.equal(w.stats().dropped, 0);
});

test("many short processes of three tools stay within the limit", posix, async () => {
  const dir = spoolDir("local");
  const tools = { ynh: UUID, ynm: UUID, ynf: ULID };
  let clock = Date.now();
  for (let i = 0; i < 300; i++) {
    for (const [service, id] of Object.entries(tools)) {
      const w = writer(dir, service, limits(2000, 1000), { instanceId: id.slice(0, -3) + String(i).padStart(3, "0") });
      w.trim.now = () => clock;
      w.writeLine(x39, 1);
      await w.close();
    }
    clock += 5 * 60_000;
  }
  for (const service of Object.keys(tools)) {
    const m = matching(dir, service);
    // The limit plus up to an hour's writing: twelve processes of 40 bytes.
    assert.ok(m.bytes <= 2000 + 12 * 40, `${service} holds ${m.bytes}`);
    assert.equal(removed(dir, service).files, 300 - m.count);
  }
});

test("the real limits, over sparse files", posix, async () => {
  const dir = spoolDir("factory");
  for (let i = 0; i < 33; i++) put(dir, old("ynm", UUID, i + 10), 8 << 20, (50 - i) * HOUR);
  await writeAndClose(dir, "ynm");
  assert.ok(matching(dir, "ynm").bytes <= DEFAULT_MAX_FOLDER_BYTES * 0.9);
});
