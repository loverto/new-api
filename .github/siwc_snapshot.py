"""SIWC 原始 Actions ZIP 的预发布与按版本取回；默认仅核验，不重新打包。

历史补发：python3 -IB .github/siwc_snapshot.py --run ID --attempt N --commit SHA prepare
可重复提供 --source DIR 复用已验证的 ZIP；显式加 --publish 才会写入 GitHub。
按需下载：将 prepare 改为 fetch，并指定 --arch amd64 --output FILE [--sha256 HASH]。
"""

import argparse
import hashlib
import json
import os
import re
import stat
import subprocess
import tempfile
import zipfile
from dataclasses import dataclass
from pathlib import Path

REPO = "loverto/new-api"
BRANCH = "siwc/rc53-compat"
WORKFLOW = ".github/workflows/siwc-build.yml"
ARCHES = ("amd64", "arm64")
API = f"repos/{REPO}"
URL = f"https://github.com/{REPO}"


def require(ok, reason):
    """校验失败立即停止，不覆盖历史制品或升级为正式版本。"""
    if not ok:
        raise ValueError(reason)


def gh(*args, payload=None, out=subprocess.PIPE):
    """仅调用 gh 的正常登录接口，不把登录信息、下载跳转地址写入日志。"""
    result = subprocess.run(
        ["gh", *args],
        input=json.dumps(payload).encode() if payload is not None else None,
        stdout=out,
        stderr=subprocess.PIPE,
        timeout=480,
    )
    if result.returncode:
        status = re.search(rb"HTTP \d{3}", result.stderr)
        detail = status[0].decode() if status else f"exit {result.returncode}"
        raise RuntimeError(f"gh {args[0]}: {detail}")
    return result.stdout


def api(path, method="GET", data=None):
    """所有元数据请求限于指定 fork。"""
    args = ["api", "--hostname", "github.com", f"{API}/{path}"]
    if data is not None:
        args.extend(["--method", method, "--input", "-"])
    return json.loads(gh(*args, payload=data))


def download(endpoint, path):
    """获取服务端 ZIP 原字节；解压再压缩会改变部署端锁定的摘要。"""
    # Actions 的 /zip 接口先返回重定向，强求二进制响应会被拒绝（415）。
    # Release 附件则必须显式请求二进制，否则拿到的是元数据。
    accept = (
        "application/octet-stream"
        if endpoint.startswith("releases/assets/")
        else "application/vnd.github+json"
    )
    with path.open("xb") as stream:
        gh(
            "api",
            "--hostname",
            "github.com",
            "-H",
            f"Accept: {accept}",
            f"{API}/{endpoint}",
            out=stream,
        )


def digest(stream):
    """流式核对文件，不执行或展开镜像。"""
    h = hashlib.sha256()
    for block in iter(lambda: stream.read(1024 * 1024), b""):
        h.update(block)
    return h.hexdigest()


@dataclass(frozen=True)
class Build:
    """运行、代次和完整源码共同构成不可互换的版本身份。"""

    run: int
    attempt: int
    commit: str

    def __post_init__(self):
        require(self.run > 0 and self.attempt > 0, "invalid run or attempt")
        require(re.fullmatch("[0-9a-f]{40}", self.commit), "full commit SHA required")

    @property
    def tag(self):
        # 斜杠隔离上游仅匹配单段标签的 '*' 发布规则，包括补发旧提交的情形。
        return f"siwc/snapshot-{self.run}.{self.attempt}-{self.commit[:12]}"

    def filename(self, arch):
        return f"new-api-siwc-linux-{arch}-{self.commit[:12]}.zip"

    def artifacts(self):
        """仅接受本分支的成功构建，或本工作流中构建门禁之后的当前发布作业。"""
        path = f"actions/runs/{self.run}"
        run = api(path)
        require(
            run["id"] == self.run
            and run["run_attempt"] == self.attempt
            and run["head_sha"] == self.commit
            and run["head_branch"] == BRANCH
            and run["repository"]["full_name"] == run["head_repository"]["full_name"] == REPO
            and run["path"] == WORKFLOW
            and run["event"] == "push",
            "unexpected workflow identity",
        )
        if run["status"] == "in_progress":
            required = {
                "GITHUB_ACTIONS": "true",
                "GITHUB_REPOSITORY": REPO,
                "GITHUB_JOB": "snapshot",
                "GITHUB_RUN_ID": str(self.run),
                "GITHUB_RUN_ATTEMPT": str(self.attempt),
                "GITHUB_SHA": self.commit,
                "GITHUB_REF": f"refs/heads/{BRANCH}",
                "GITHUB_WORKFLOW_REF": f"{REPO}/{WORKFLOW}@refs/heads/{BRANCH}",
            }
            require(all(os.getenv(k) == v for k, v in required.items()), "not this snapshot job")
        else:
            require(
                run["status"] == "completed" and run["conclusion"] == "success",
                "historical run did not succeed",
            )
        jobs = api(f"{path}/attempts/{self.attempt}/jobs?per_page=100")["jobs"]
        for name in [
            "Rolling quota on SQLite, MySQL and PostgreSQL (linux/amd64)",
            *(f"Test and package linux/{arch}" for arch in ARCHES),
        ]:
            matches = [job["conclusion"] for job in jobs if job["name"] == name]
            require(matches == ["success"], f"missing successful gate: {name}")
        response = api(f"{path}/artifacts?per_page=100")
        require(response["total_count"] == len(response["artifacts"]), "incomplete artifact list")
        suffix = "" if self.attempt == 1 else f"-r{self.attempt}"
        found = {}
        for arch in ARCHES:
            name = f"new-api-siwc-linux-{arch}-{self.commit}{suffix}"
            matches = [a for a in response["artifacts"] if a["name"] == name]
            require(len(matches) == 1, f"require exactly one artifact: {name}")
            item = matches[0]
            source = item["workflow_run"]
            require(
                not item["expired"]
                and source["id"] == self.run
                and source["head_sha"] == self.commit
                and source["head_branch"] == BRANCH
                and source["head_repository_id"] == source["repository_id"]
                and re.fullmatch("sha256:[0-9a-f]{64}", item["digest"]),
                f"invalid or expired artifact: {name}",
            )
            found[arch] = item
        return found

    def verify_zip(self, path, arch, size, checksum):
        """双重核对 Actions ZIP 与内层归档；严格限制允许公开的成员。"""
        meta = path.lstat()
        require(stat.S_ISREG(meta.st_mode) and meta.st_size == size, "wrong ZIP type or size")
        with path.open("rb") as stream:
            require(digest(stream) == checksum, f"{arch}: ZIP digest mismatch")
        archive = self.filename(arch)[:-4] + ".tar.gz"
        expected = {
            "LICENSE",
            "NOTICE",
            "THIRD-PARTY-LICENSES.md",
            "SOURCE.txt",
            archive,
            archive + ".sha256",
        }
        source = (
            f"Image: new-api-siwc:v1.0.0-rc.53-siwc.{self.commit[:12]}-{arch}\n"
            f"Source: {URL}/tree/{self.commit}\n"
        ).encode()
        with zipfile.ZipFile(path) as z:
            require(
                len(z.infolist()) == len(expected) and set(z.namelist()) == expected,
                "unexpected ZIP contents",
            )
            require(
                all(i.file_size <= 2**20 for i in z.infolist() if i.filename != archive),
                "oversized ZIP metadata",
            )
            require(z.read("SOURCE.txt") == source, "image identity mismatch")
            with z.open(archive) as stream:
                image_hash = digest(stream)
            require(
                z.read(archive + ".sha256") == f"{image_hash}  {archive}\n".encode(),
                "inner checksum mismatch",
            )
        return image_hash

    def prepare(self, directory, sources):
        """无本地副本时按本轮制品 ID 下载，永不从用户目录批量收集文件。"""
        manifest = {
            "repository": REPO,
            "branch": BRANCH,
            "commit": self.commit,
            "run": self.run,
            "attempt": self.attempt,
            "images": {},
        }
        files = {}
        for arch, item in self.artifacts().items():
            name = self.filename(arch)
            candidates = [base / name for base in sources if (base / name).exists()]
            require(len(candidates) <= 1, f"ambiguous source: {name}")
            if candidates:
                path = candidates[0]
            else:
                path = directory / name
                download(f"actions/artifacts/{item['id']}/zip", path)
            checksum = item["digest"].split(":")[1]
            inner = self.verify_zip(path, arch, item["size_in_bytes"], checksum)
            manifest["images"][arch] = {
                "file": name,
                "artifact_id": item["id"],
                "bytes": item["size_in_bytes"],
                "sha256": checksum,
                "tar_gz_sha256": inner,
            }
            files[name] = (path, checksum)
        metadata = directory / "snapshot.json"
        metadata.write_text(json.dumps(manifest, indent=2, sort_keys=True) + "\n", encoding="utf-8")
        files[metadata.name] = (metadata, hashlib.sha256(metadata.read_bytes()).hexdigest())
        sums = directory / "SHA256SUMS"
        sums.write_text("".join(f"{h}  {n}\n" for n, (_, h) in files.items()), encoding="ascii")
        files[sums.name] = (sums, hashlib.sha256(sums.read_bytes()).hexdigest())
        return files

    def check_tag(self, required):
        """同名标签不能指向其他提交，也不自动修复或改写标签。"""
        refs = api(f"git/matching-refs/tags/{self.tag}")
        exact = [r["object"] for r in refs if r["ref"] == f"refs/tags/{self.tag}"]
        if not exact and not required:
            return
        require(
            len(exact) == 1 and exact[0]["type"] == "commit" and exact[0]["sha"] == self.commit,
            "unexpected or missing tag target",
        )

    def publish(self, files):
        """先核对草稿附件，再公开；重试只补缺件，拒绝替换已上传的字节。"""
        self.check_tag(required=False)
        page = 1
        while True:
            batch = api(f"releases?per_page=100&page={page}")
            matching = [r for r in batch if r["tag_name"] == self.tag]
            if matching or len(batch) < 100:
                break
            page += 1
        title = f"SIWC Snapshot {self.run}.{self.attempt} · {self.commit[:12]}"
        if matching:
            require(len(matching) == 1, "duplicate release")
            release = matching[0]
        else:
            notes = (
                "Linux AMD64 / ARM64 双架构预发布，非正式版本。保留 CI 原始 ZIP，未重新压缩。\n\n"
                f"- 源码与变更：[{self.commit}]({URL}/commit/{self.commit})\n"
                f"- 构建：[运行 {self.run} · 第 {self.attempt} 次]"
                f"({URL}/actions/runs/{self.run}/attempts/{self.attempt})\n"
                "- `snapshot.json` 记录两种架构的制品编号、大小及内外层 SHA-256。\n"
                "- 下载两个 ZIP、清单及校验文件后运行 `sha256sum -c SHA256SUMS`。"
            )
            release = api(
                "releases",
                "POST",
                {
                    "name": title,
                    "tag_name": self.tag,
                    "target_commitish": self.commit,
                    "draft": True,
                    "prerelease": True,
                    "body": notes,
                },
            )
        endpoint = f"releases/{release['id']}"
        check_release(release, self, files, title)
        if release["draft"]:
            present = {a["name"] for a in release["assets"]}
            for name, (path, checksum) in files.items():
                if name in present:
                    continue
                with path.open("rb") as stream:
                    require(digest(stream) == checksum, "source changed before upload")
                gh("release", "upload", self.tag, str(path), "--repo", f"github.com/{REPO}")
            draft = api(endpoint)
            require(draft["draft"], "draft was published concurrently")
            check_release(draft, self, files, title, complete=True)
            self.check_tag(required=False)
            api(endpoint, "PATCH", {"draft": False, "prerelease": True, "make_latest": "false"})
        final = api(endpoint)
        require(not final["draft"], "release still a draft")
        check_release(final, self, files, title, complete=True)
        self.check_tag(required=True)
        print(final["html_url"])

    def fetch(self, arch, output, pinned):
        """直接按版本获取一个原 ZIP，不依赖 Actions 留存期或已有工作区。"""
        self.check_tag(required=True)
        release = api(f"releases/tags/{self.tag}")
        require(not release["draft"] and release["tag_name"] == self.tag, "unpublished release")
        name = self.filename(arch)
        assets = [a for a in release["assets"] if a["name"] == name]
        require(len(assets) == 1 and assets[0]["state"] == "uploaded", "missing release asset")
        asset = assets[0]
        require(re.fullmatch("sha256:[0-9a-f]{64}", asset["digest"]), "missing asset digest")
        checksum = asset["digest"].split(":")[1]
        require(pinned is None or checksum == pinned, "release differs from pinned checksum")
        if os.path.lexists(output):
            self.verify_zip(output, arch, asset["size"], checksum)
            return
        with tempfile.TemporaryDirectory(dir=output.parent) as tmp:
            candidate = Path(tmp) / name
            download(f"releases/assets/{asset['id']}", candidate)
            self.verify_zip(candidate, arch, asset["size"], checksum)
            os.link(candidate, output)


def check_release(release, build, files, title, complete=False):
    """验证 GitHub 返回的每件大小、摘要和状态，拒绝混入其他附件。"""
    require(
        release["prerelease"]
        and release["tag_name"] == build.tag
        and release["target_commitish"] == build.commit
        and release["name"] == title,
        "release identity conflict",
    )
    seen = set()
    for asset in release["assets"]:
        name = asset["name"]
        require(name in files and name not in seen, "unexpected release asset")
        path, checksum = files[name]
        require(
            asset["state"] == "uploaded"
            and asset["size"] == path.stat().st_size
            and asset["digest"] == "sha256:" + checksum,
            f"asset conflict: {name}",
        )
        seen.add(name)
    if complete or not release["draft"]:
        require(seen == set(files), "incomplete release")


def main():
    """只有 prepare --publish 会修改远端；不支持覆盖、删除或正式发布。"""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--run", type=int, required=True)
    parser.add_argument("--attempt", type=int, required=True)
    parser.add_argument("--commit", required=True)
    commands = parser.add_subparsers(dest="command", required=True)
    prepare = commands.add_parser("prepare")
    prepare.add_argument("--source", type=Path, action="append", default=[])
    prepare.add_argument("--publish", action="store_true")
    fetch = commands.add_parser("fetch")
    fetch.add_argument("--arch", choices=ARCHES, required=True)
    fetch.add_argument("--output", type=Path, required=True)
    fetch.add_argument("--sha256")
    args = parser.parse_args()
    build = Build(args.run, args.attempt, args.commit)
    if args.command == "fetch":
        build.fetch(args.arch, args.output, args.sha256)
        return
    with tempfile.TemporaryDirectory() as tmp:
        files = build.prepare(Path(tmp), args.source)
        print(build.tag, {n: h for n, (_, h) in files.items()}, flush=True)
        if args.publish:
            build.publish(files)


if __name__ == "__main__":
    os.umask(0o077)
    main()
