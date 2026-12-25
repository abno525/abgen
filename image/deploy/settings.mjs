// Prints a project's settings as wrangler reads them, and which files in its
// assets folder must not go online: wrangler would send .git and .dev.vars too.
// With "keep", files with settings become copies first: what changes in the
// project from then on isn't seen in this container any more.
import { copyFileSync, existsSync, readdirSync, readFileSync, realpathSync, renameSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import ignore from "ignore";
import { unstable_readConfig as read } from "wrangler";

const PRIVATE = /^(\.git|\.env|\.env\..+|\.dev\.vars|\.dev\.vars\..+|id_(rsa|dsa|ecdsa|ed25519)|\.npmrc|\.netrc|\.git-credentials|\.claude|\.wrangler)$/;
const EXAMPLE = /\.(example|sample|template)$/;
const secret = (path) => path.split("/").some((n) => PRIVATE.test(n) && !EXAMPLE.test(n));
const key = (path) => /\.(pem|key)$/.test(path) && /PRIVATE KEY/.test(readFileSync(path, "latin1").slice(0, 4096));

// What a link leads to outside the project is nobody's to publish: wrangler's own
// environment is there as a file, too.
const home = realpathSync(process.cwd());
const outside = (real) => real !== home && !real.startsWith(home + "/");

// Claude Code leaves empty folders called .claude wherever it works.
const empty = (dir) => !readdirSync(dir, { recursive: true, withFileTypes: true }).some((e) => !e.isDirectory());

// leaks follows links as wrangler does. What a link leads to counts, by whatever
// name it is there.
function leaks(dir) {
  const rules = ignore(), own = join(dir, ".assetsignore"), found = [];
  if (existsSync(own)) rules.add(readFileSync(own, "utf8"));
  const walk = (at, above) => {
    for (const name of readdirSync(at)) {
      const path = join(at, name), rel = relative(dir, path);
      if (found.length > 9 || rules.ignores(rel) || rules.ignores(rel + "/")) continue;
      if (!existsSync(path)) continue; // a link to nowhere
      const real = realpathSync(path), folder = statSync(path).isDirectory();
      if (folder && !outside(real) && empty(real)) continue;
      if (outside(real) || secret(name) || secret(relative(home, real)) || (!folder && (key(path) || key(real)))) found.push(relative(process.cwd(), path));
      else if (folder && !above.includes(real)) walk(path, [...above, real]);
    }
  };
  walk(dir, [realpathSync(dir)]);
  return found;
}

function keep(file) {
  if (!existsSync(file)) return;
  copyFileSync(file, file + ".abgen");
  renameSync(file + ".abgen", file);
}

let out;
try {
  const env = process.argv[2] || undefined, settings = () => read({ env }, { hideWarnings: true, useRedirectIfAvailable: true });
  if (process.argv[3] === "keep") {
    for (const f of ["wrangler.json", "wrangler.jsonc", "wrangler.toml", ".wrangler/deploy/config.json"]) keep(f);
    keep(settings().configPath);
  }
  const c = settings();
  const routes = [...(c.routes ?? []), ...(c.route ? [c.route] : [])].map((r) => (typeof r === "string" ? { pattern: r } : r));
  const assets = c.assets?.directory && resolve(dirname(c.configPath), c.assets.directory);
  out = {
    name: c.name ?? "", account: c.account_id ?? "", build: c.build?.command ?? "",
    hosts: routes.filter((r) => r.custom_domain).map((r) => r.pattern),
    routes: routes.filter((r) => !r.custom_domain).map((r) => r.pattern),
    dev: c.workers_dev ?? routes.length === 0,
    leaks: assets && existsSync(assets) ? leaks(assets) : [],
  };
} catch (err) {
  out = { error: String(err.message || err).trim() };
}
console.log("\nabgen-report " + JSON.stringify(out));
