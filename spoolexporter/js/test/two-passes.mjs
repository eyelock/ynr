// Waits for the go file, then runs one pass over the folder in argv[2], for the
// test of two passes at once.
import { existsSync } from "node:fs";
import { FolderTrim } from "../dist/trim.js";

const [dir, go] = process.argv.slice(2);
const t = new FolderTrim(dir, "ynm", { errors: 0 });
t.limits = { bytes: 1000, files: 10_000, listMs: 60_000, removeMs: 60_000 };
process.stdout.write("ready\n");
while (!existsSync(go)) await new Promise((r) => setTimeout(r, 1));
t.pass(`${dir}/.ynm.trim-at`, Date.now());
