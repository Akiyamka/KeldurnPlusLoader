#!/usr/bin/env python3
"""Publish Keldurn updates for KeldurnPlusLoader.

    python3 -I publish/keldurn-publish.py [--config publish.json] [--local DIR] COMMAND

Commands:
  keygen                  create the signing key and write its public half to internal/update/trusted.pub
                          (rebuild the loader afterwards; old loaders will reject manifests signed by a new key)
  addons [--dry-run]      publish the addon folders listed in the config ("addons" component)
  game DIR [--exe NAME] [--version V] [--dry-run]
                          publish a Windows build folder as the "game" component; files listed in
                          game.rename (build path -> install path) are installed under the new name
  loader [EXE] [--dry-run]
                          publish a new loader executable (default dist/KeldurnPlusLoader.exe); installed
                          loaders replace themselves with it on their next start
  status                  show what is published
  gc                      delete objects that neither the current nor the previous manifest uses

Server layout under remote.path (served at base_url):
  manifest.json           {"manifest": "<JSON text>", "signature": "<base64 ed25519>"}
  manifest.prev.json      the previous one, kept so a loader that is mid-download still finds its objects
  objects/<sha256>        gzip of the file content

Requires: openssl (ed25519 signing), and ssh + rsync for the remote server.
"""
import argparse
import base64
import datetime
import fnmatch
import gzip
import hashlib
import json
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
TRUSTED_PUB = REPO / "internal" / "update" / "trusted.pub"
CACHE = REPO / ".build" / "objects"
SKIP = [".git", ".gitignore", ".DS_Store", "Thumbs.db", "desktop.ini", "__pycache__", "*.orig", "*.rej", "*.bak", "*.swp", "*~"]
STATE_DIR = ".keldurn-loader"
PRECOMPRESSED = {".ogg", ".mp3", ".zip", ".png", ".jpg", ".jpeg"}  # gzip cannot shrink these; pack them fast
RESERVED = {"CON", "PRN", "AUX", "NUL", *(f"COM{i}" for i in range(1, 10)), *(f"LPT{i}" for i in range(1, 10))}


def say(msg):
    print(f"keldurn-publish: {msg}", flush=True)


def die(msg):
    sys.exit(f"keldurn-publish: {msg}")


def run(cmd, data=None, check=True):
    r = subprocess.run(cmd, input=data, capture_output=True)
    if check and r.returncode != 0:
        die(f"{' '.join(map(shlex.quote, cmd))} failed:\n{r.stderr.decode(errors='replace').strip()}")
    return r


# ---------------------------------------------------------------- remote storage

class SSHRemote:
    def __init__(self, host, path):
        self.host, self.path = host, path.rstrip("/")

    def sh(self, script, data=None, check=True):
        return run(["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", self.host, script], data, check)

    def read(self, name):
        p = shlex.quote(f"{self.path}/{name}")
        r = self.sh(f"if test -f {p}; then cat {p}; else exit 3; fi", check=False)
        if r.returncode == 3:
            return None
        if r.returncode != 0:
            die(f"cannot read {name} from {self.host}: {r.stderr.decode(errors='replace').strip()}")
        return r.stdout

    def objects(self):
        d = shlex.quote(f"{self.path}/objects")
        out = self.sh(f"mkdir -p {d} && chmod 755 {shlex.quote(self.path)} {d} && ls -1 {d}").stdout.decode()
        return {n for n in out.split() if len(n) == 64}

    def upload(self, files):
        """files: paths inside CACHE; the list goes through stdin (thousands of names overflow argv)."""
        if not files:
            return
        names = "\n".join(Path(f).name for f in files).encode()
        run(["rsync", "-t", "--chmod=F644", "-e", "ssh -o BatchMode=yes", "--files-from=-",
             f"{CACHE}/", f"{self.host}:{self.path}/objects/"], data=names)

    def put_manifest(self, data):
        p = shlex.quote(self.path)
        self.sh(f"cd {p} && cat > .manifest.json.tmp && chmod 644 .manifest.json.tmp && "
                f"if test -f manifest.json; then cp -p manifest.json manifest.prev.json; fi && "
                f"mv -f .manifest.json.tmp manifest.json", data=data)

    def remove(self, names):
        if names:
            d = shlex.quote(f"{self.path}/objects")
            self.sh(f"cd {d} && xargs rm -f --", data="\n".join(names).encode())

    def describe(self):
        return f"{self.host}:{self.path}"

    def disk(self):
        r = self.sh(f"df -h {shlex.quote(self.path)} | tail -1", check=False)
        return r.stdout.decode().strip()


class LocalRemote:
    def __init__(self, path):
        self.path = Path(path)

    def read(self, name):
        p = self.path / name
        return p.read_bytes() if p.is_file() else None

    def objects(self):
        (self.path / "objects").mkdir(parents=True, exist_ok=True)
        return {p.name for p in (self.path / "objects").iterdir() if len(p.name) == 64}

    def upload(self, files):
        for f in files:
            shutil.copyfile(f, self.path / "objects" / Path(f).name)

    def put_manifest(self, data):
        cur = self.path / "manifest.json"
        if cur.exists():
            shutil.copyfile(cur, self.path / "manifest.prev.json")
        tmp = self.path / ".manifest.json.tmp"
        tmp.write_bytes(data)
        os.replace(tmp, cur)

    def remove(self, names):
        for n in names:
            (self.path / "objects" / n).unlink(missing_ok=True)

    def describe(self):
        return str(self.path)

    def disk(self):
        u = shutil.disk_usage(self.path)
        return f"{u.free / 1e9:.1f} GB free"


# ---------------------------------------------------------------- signing

def trusted_pub_pem():
    if not TRUSTED_PUB.exists():
        die(f"{TRUSTED_PUB} is missing; run `keygen` first")
    raw = base64.b64decode(TRUSTED_PUB.read_text().strip())
    if len(raw) != 32:
        die(f"{TRUSTED_PUB} is not a 32-byte ed25519 key")
    der = bytes.fromhex("302a300506032b6570032100") + raw
    return "-----BEGIN PUBLIC KEY-----\n" + base64.b64encode(der).decode() + "\n-----END PUBLIC KEY-----\n"


def sign(key, data):
    with tempfile.TemporaryDirectory() as t:
        msg = Path(t, "m")
        msg.write_bytes(data)
        sig = run(["openssl", "pkeyutl", "-sign", "-inkey", str(key), "-rawin", "-in", str(msg)]).stdout
    if len(sig) != 64:
        die("openssl produced an unexpected signature")
    if not verify(data, sig):
        die(f"the signing key {key} does not match {TRUSTED_PUB}; the loader would reject this manifest")
    return sig


def verify(data, sig):
    with tempfile.TemporaryDirectory() as t:
        Path(t, "m").write_bytes(data)
        Path(t, "s").write_bytes(sig)
        Path(t, "k").write_text(trusted_pub_pem())
        r = run(["openssl", "pkeyutl", "-verify", "-pubin", "-inkey", str(Path(t, "k")), "-rawin",
                 "-in", str(Path(t, "m")), "-sigfile", str(Path(t, "s"))], check=False)
    return r.returncode == 0


def open_envelope(data, what):
    env = json.loads(data)
    text = env["manifest"].encode()
    if not verify(text, base64.b64decode(env["signature"])):
        die(f"{what}: signature does not verify against {TRUSTED_PUB}")
    return json.loads(text)


# ---------------------------------------------------------------- manifest helpers

def check_path(p):
    def bad(why):
        die(f"invalid install path {p!r}: {why}")
    if not p or p.startswith("/"):
        bad("empty or absolute")
    if any(c in p for c in '\\:*?"<>|'):
        bad("character not allowed on Windows")
    for seg in p.split("/"):
        if seg in ("", ".", ".."):
            bad("empty segment or ..")
        if seg.endswith((".", " ")):
            bad("trailing dot or space")
        if any(ord(c) < 0x20 for c in seg):
            bad("control character")
        if seg.split(".")[0].upper() in RESERVED:
            bad("reserved Windows name")
    if p.split("/")[0].lower() == STATE_DIR:
        bad("loader state folder")


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


def pack(path, sha):
    """gzip the file into the local object cache; returns the cached object path."""
    obj = CACHE / sha
    if not obj.exists():
        CACHE.mkdir(parents=True, exist_ok=True)
        tmp = obj.with_suffix(".tmp")
        with open(path, "rb") as src, open(tmp, "wb") as raw:
            level = 1 if Path(path).suffix.lower() in PRECOMPRESSED else 9
            with gzip.GzipFile(fileobj=raw, mode="wb", compresslevel=level, mtime=0, filename="") as gz:
                shutil.copyfileobj(src, gz, 1 << 20)
        os.replace(tmp, obj)
    return obj


def skipped(name, rel="", exclude=()):
    return any(fnmatch.fnmatch(name, pat) for pat in SKIP) or \
        any(fnmatch.fnmatch(name, pat) or fnmatch.fnmatch(rel, pat) for pat in exclude)


def collect(src, prefix, exclude=()):
    """Every file under src as (install path, local path), install path = prefix/relative.
    exclude: glob patterns matched against each file or folder name and its path relative to src."""
    src = Path(src)
    if not src.is_dir():
        die(f"{src} is not a folder")
    out = []
    for dirpath, dirnames, filenames in os.walk(src):
        reldir = Path(dirpath).relative_to(src).as_posix()
        relpath = (lambda n: n if reldir == "." else f"{reldir}/{n}")
        dirnames[:] = sorted(d for d in dirnames if not skipped(d, relpath(d), exclude))
        for name in sorted(filenames):
            if skipped(name, relpath(name), exclude):
                continue
            local = Path(dirpath, name)
            rel = local.relative_to(src).as_posix()
            path = f"{prefix}/{rel}" if prefix else rel
            check_path(path)
            out.append((path, local))
    return out


def component(files, version, launch=None):
    entries = []
    for path, local in files:
        sha = sha256_file(local)
        obj = pack(local, sha)
        entries.append({"path": path, "sha256": sha, "size": local.stat().st_size, "packed": obj.stat().st_size})
    c = {"version": version, "files": entries}
    if launch:
        c["launch"] = launch
    return c


def check_overlaps(manifest):
    seen = {}
    for name, c in manifest["components"].items():
        if name == "loader":
            continue
        for f in c["files"]:
            k = f["path"].lower()
            if k in seen:
                die(f"{f['path']} is in both {seen[k]} and {name}")
            seen[k] = name


# ---------------------------------------------------------------- commands

class Publisher:
    def __init__(self, args):
        self.args = args
        cfg_path = Path(args.config)
        self.cfg = json.loads(cfg_path.read_text())
        self.cfg_dir = cfg_path.resolve().parent
        if args.local:
            self.remote = LocalRemote(args.local)
        else:
            r = self.cfg["remote"]
            self.remote = SSHRemote(r["ssh"], r["path"])
        self.key = self.resolve(self.cfg["key"])

    def resolve(self, p):
        p = Path(os.path.expanduser(p))
        return p if p.is_absolute() else (self.cfg_dir / p).resolve()

    def current(self):
        data = self.remote.read("manifest.json")
        if data is None:
            return {"format": 1, "serial": 0, "published": "", "components": {}}
        return open_envelope(data, f"{self.remote.describe()}/manifest.json")

    def publish(self, name, comp):
        m = self.current()
        old = m["components"].get(name)
        m["components"][name] = comp
        check_overlaps(m)
        files = comp["files"]
        size = sum(f["size"] for f in files)
        packed = sum(f["packed"] for f in files)
        if old and [(f["path"], f["sha256"]) for f in old["files"]] == [(f["path"], f["sha256"]) for f in files] \
                and old.get("launch") == comp.get("launch"):
            say(f"{name}: nothing changed since version {old['version']}; not publishing")
            return
        changed = self.diff(old, comp)
        say(f"{name} {comp['version']}: {len(files)} files, {size / 1e6:.1f} MB ({packed / 1e6:.1f} MB packed)")
        for line in changed:
            print("   ", line)
        if self.args.dry_run:
            say("dry run: nothing uploaded")
            return

        have = self.remote.objects()
        missing = sorted({f["sha256"] for f in files} - have)
        if missing:
            up = sum((CACHE / s).stat().st_size for s in missing)
            say(f"uploading {len(missing)} objects, {up / 1e6:.1f} MB, to {self.remote.describe()}")
            self.remote.upload([CACHE / s for s in missing])

        m["format"] = 1
        m["serial"] = max(m["serial"] + 1, int(time.time()))
        m["published"] = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        text = json.dumps(m, ensure_ascii=False, indent=1, sort_keys=True).encode()
        env = {"manifest": text.decode(), "signature": base64.b64encode(sign(self.key, text)).decode()}
        self.remote.put_manifest(json.dumps(env, ensure_ascii=False).encode())
        say(f"published {name} {comp['version']} (serial {m['serial']}) at {self.cfg['base_url']}manifest.json")
        self.gc()

    @staticmethod
    def diff(old, new):
        before = {f["path"]: f["sha256"] for f in (old or {}).get("files", [])}
        after = {f["path"]: f["sha256"] for f in new["files"]}
        lines = [f"+ {p}" for p in sorted(after.keys() - before.keys())]
        lines += [f"~ {p}" for p in sorted(after.keys() & before.keys()) if after[p] != before[p]]
        lines += [f"- {p}" for p in sorted(before.keys() - after.keys())]
        if len(lines) > 40:
            lines = lines[:40] + [f"… and {len(lines) - 40} more"]
        return lines

    def gc(self):
        keep = set()
        for name in ("manifest.json", "manifest.prev.json"):
            data = self.remote.read(name)
            if data is None:
                continue
            m = json.loads(json.loads(data)["manifest"])
            for c in m["components"].values():
                keep.update(f["sha256"] for f in c["files"])
        drop = sorted(self.remote.objects() - keep)
        if drop:
            say(f"gc: removing {len(drop)} unused objects")
            self.remote.remove(drop)

    # -- commands

    def cmd_keygen(self):
        if self.key.exists() and not self.args.force:
            die(f"{self.key} already exists (pass --force to replace it; existing loaders would then reject updates)")
        self.key.parent.mkdir(parents=True, exist_ok=True)
        os.chmod(self.key.parent, 0o700)
        tmp = self.key.with_suffix(".tmp")
        old = os.umask(0o077)
        try:
            run(["openssl", "genpkey", "-algorithm", "ed25519", "-out", str(tmp)])
        finally:
            os.umask(old)
        der = run(["openssl", "pkey", "-in", str(tmp), "-pubout", "-outform", "DER"]).stdout
        os.replace(tmp, self.key)
        TRUSTED_PUB.write_text(base64.b64encode(der[-32:]).decode() + "\n")
        say(f"private key: {self.key} (keep it; never commit it)")
        say(f"public key:  {TRUSTED_PUB} — rebuild the loader with build.sh")

    def cmd_addons(self):
        a = self.cfg["addons"]
        files = []
        for src in a["sources"]:
            path = self.resolve(src["from"])
            files += collect(path, f"{a['target'].strip('/')}/{src['name']}", src.get("exclude", ()))
        version = self.args.version or time.strftime("%Y%m%d-%H%M%S")
        self.publish("addons", component(files, version))

    def cmd_game(self):
        g = self.cfg["game"]
        launch = {"exe": self.args.exe or g["launch"]["exe"], "args": g["launch"]["args"]}
        rename = g.get("rename", {})
        files = []
        for path, local in collect(self.args.dir, "", g.get("exclude", ())):
            path = rename.get(path, path)
            check_path(path)
            files.append((path, local))
        if launch["exe"] not in {p for p, _ in files}:
            die(f"{launch['exe']} is not in {self.args.dir} (pass --exe NAME)")
        version = self.args.version or Path(self.args.dir).resolve().name
        self.publish("game", component(files, version, launch))

    def cmd_loader(self):
        exe = Path(self.args.exe or REPO / "dist" / "KeldurnPlusLoader.exe")
        if not exe.is_file():
            die(f"{exe} not found; build it with build.sh")
        ver_file = exe.with_suffix(".version")
        version = self.args.version or (ver_file.read_text().strip() if ver_file.exists() else time.strftime("%Y%m%d-%H%M%S"))
        self.publish("loader", component([("KeldurnPlusLoader.exe", exe)], version))

    def cmd_status(self):
        data = self.remote.read("manifest.json")
        if data is None:
            say(f"nothing published at {self.remote.describe()}")
            return
        m = open_envelope(data, "manifest.json")
        say(f"{self.cfg['base_url']}manifest.json: serial {m['serial']}, published {m['published']}, signature ok")
        for name, c in sorted(m["components"].items()):
            size = sum(f["size"] for f in c["files"]) / 1e6
            extra = f", launch {c['launch']['exe']} {' '.join(c['launch']['args'])}" if c.get("launch") else ""
            print(f"    {name:7} {c['version']:24} {len(c['files']):5} files {size:9.1f} MB{extra}")
        print(f"    server disk: {self.remote.disk()}")

    def cmd_gc(self):
        self.gc()


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--config", default=str(REPO / "publish.json"))
    ap.add_argument("--local", metavar="DIR", help="publish into a local folder instead of the ssh remote (testing)")
    sub = ap.add_subparsers(dest="command", required=True)
    k = sub.add_parser("keygen")
    k.add_argument("--force", action="store_true")
    for name in ("addons", "game", "loader"):
        p = sub.add_parser(name)
        if name == "game":
            p.add_argument("dir")
            p.add_argument("--exe")
        if name == "loader":
            p.add_argument("exe", nargs="?")
        p.add_argument("--version")
        p.add_argument("--dry-run", action="store_true")
    sub.add_parser("status")
    sub.add_parser("gc")
    args = ap.parse_args()
    if shutil.which("openssl") is None:
        die("openssl is required")
    getattr(Publisher(args), "cmd_" + args.command)()


if __name__ == "__main__":
    main()
