import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { accessSync, constants, existsSync, statSync } from "node:fs";
import { chmod, mkdir, rename, rm, writeFile } from "node:fs/promises";
import { homedir } from "node:os";
import { delimiter, dirname, join } from "node:path";

export const FACTORY_RELEASE_REPO = "zaharchenko-evgeny/go-slop-factory";

export type BinarySource = "env" | "package" | "path" | "cache" | "build" | "download";

export interface ResolvedBinary {
  path: string;
  source: BinarySource;
}

/** Runs a process with an explicit environment; only used for `go build`. */
export type BuildExecFn = (
  command: string,
  args: string[],
  options: { cwd: string; env: NodeJS.ProcessEnv },
) => Promise<{ code: number; stderr: string }>;

export interface ResolveBinaryOptions {
  packageRoot: string;
  version: string;
  env?: NodeJS.ProcessEnv;
  homeDir?: string;
  platform?: NodeJS.Platform;
  arch?: string;
  buildExec?: BuildExecFn;
  fetchFn?: typeof fetch;
  repo?: string;
}

// internal/state uses Unix flock, so only darwin and linux releases are built.
const GOOS: Partial<Record<NodeJS.Platform, string>> = { darwin: "darwin", linux: "linux" };
const GOARCH: Record<string, string> = { x64: "amd64", arm64: "arm64" };

/** Release asset name for a Node platform/arch pair, e.g. `factory-darwin-arm64`. */
export function platformAssetName(platform: string, arch: string): string {
  const goos = GOOS[platform as NodeJS.Platform];
  const goarch = GOARCH[arch];
  if (!goos || !goarch) throw new Error(`no factory release for ${platform}/${arch}`);
  return `factory-${goos}-${goarch}`;
}

export function factoryCachePath(homeDir: string, version: string): string {
  return join(homeDir, ".pi", "agent", "cache", "go-slop-factory", version, "factory");
}

function isExecutable(path: string): boolean {
  try {
    if (!statSync(path).isFile()) return false;
    accessSync(path, constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

function findOnPath(name: string, env: NodeJS.ProcessEnv, platform: string): string | undefined {
  const names = platform === "win32" ? [`${name}.exe`, name] : [name];
  for (const dir of (env.PATH ?? "").split(delimiter)) {
    if (!dir) continue;
    for (const candidate of names) {
      const full = join(dir, candidate);
      if (isExecutable(full)) return full;
    }
  }
  return undefined;
}

const defaultBuildExec: BuildExecFn = (command, args, options) =>
  new Promise((resolve) => {
    execFile(command, args, { cwd: options.cwd, env: options.env, maxBuffer: 16 * 1024 * 1024 }, (error, _stdout, stderr) => {
      const code = error ? (typeof error.code === "number" ? error.code : 1) : 0;
      resolve({ code, stderr: String(stderr) });
    });
  });

/** Writes via a temp file in the same directory and renames, so a crash never leaves a half binary at `target`. */
async function installAtomically(target: string, write: (tmp: string) => Promise<void>): Promise<void> {
  await mkdir(dirname(target), { recursive: true });
  const tmp = `${target}.tmp-${process.pid}-${Date.now()}`;
  try {
    await write(tmp);
    await chmod(tmp, 0o755);
    await rename(tmp, target);
  } finally {
    await rm(tmp, { force: true });
  }
}

async function downloadRelease(opts: Required<Pick<ResolveBinaryOptions, "version" | "repo">> & {
  asset: string;
  target: string;
  expectedSha256?: string;
  fetchFn: typeof fetch;
}): Promise<void> {
  const url = `https://github.com/${opts.repo}/releases/download/v${opts.version}/${opts.asset}`;
  const response = await opts.fetchFn(url);
  if (!response.ok) throw new Error(`download ${url}: HTTP ${response.status}`);
  const bytes = Buffer.from(await response.arrayBuffer());
  let expected = opts.expectedSha256?.trim().toLowerCase();
  if (!expected) {
    const sidecar = await opts.fetchFn(`${url}.sha256`);
    if (sidecar.ok) expected = (await sidecar.text()).trim().split(/\s+/)[0]?.toLowerCase();
  }
  if (expected) {
    const actual = createHash("sha256").update(bytes).digest("hex");
    if (actual !== expected) throw new Error(`checksum mismatch for ${opts.asset}: expected ${expected}, got ${actual}`);
  }
  await installAtomically(opts.target, (tmp) => writeFile(tmp, bytes));
}

/**
 * Finds the factory binary: FACTORY_BIN, the package's own binary, PATH, the version cache,
 * a fresh `go build` from a source checkout, then the GitHub release asset.
 */
export async function resolveFactoryBinary(options: ResolveBinaryOptions): Promise<ResolvedBinary> {
  const env = options.env ?? process.env;
  const platform = options.platform ?? process.platform;
  const exe = platform === "win32" ? "factory.exe" : "factory";

  if (env.FACTORY_BIN) {
    if (!isExecutable(env.FACTORY_BIN)) throw new Error(`FACTORY_BIN is not an executable file: ${env.FACTORY_BIN}`);
    return { path: env.FACTORY_BIN, source: "env" };
  }
  for (const candidate of [join(options.packageRoot, "bin", exe), join(options.packageRoot, exe)]) {
    if (isExecutable(candidate)) return { path: candidate, source: "package" };
  }
  const onPath = findOnPath("factory", env, platform);
  if (onPath) return { path: onPath, source: "path" };

  // shortcut: the cache is keyed by package version only, so a source checkout keeps its first build; delete the cache dir to rebuild.
  const cached = factoryCachePath(options.homeDir ?? homedir(), options.version);
  if (isExecutable(cached)) return { path: cached, source: "cache" };

  const goBin = findOnPath("go", env, platform);
  if (goBin && existsSync(join(options.packageRoot, "cmd", "factory", "main.go"))) {
    const buildExec = options.buildExec ?? defaultBuildExec;
    await installAtomically(cached, async (tmp) => {
      const result = await buildExec(goBin, ["build", "-o", tmp, "./cmd/factory"], {
        cwd: options.packageRoot,
        env: { ...env, CGO_ENABLED: "0" },
      });
      if (result.code !== 0) throw new Error(`go build ./cmd/factory failed (exit ${result.code}): ${result.stderr.trim()}`);
    });
    return { path: cached, source: "build" };
  }

  await downloadRelease({
    version: options.version,
    repo: options.repo ?? FACTORY_RELEASE_REPO,
    asset: platformAssetName(platform, options.arch ?? process.arch),
    target: cached,
    expectedSha256: env.FACTORY_BIN_SHA256,
    fetchFn: options.fetchFn ?? fetch,
  });
  return { path: cached, source: "download" };
}
