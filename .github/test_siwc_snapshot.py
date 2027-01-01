"""离线验证原始制品约束、草稿续传及旧版本取回，不访问 GitHub 或启动镜像。"""

import hashlib
import json
import os
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

import siwc_snapshot as siwc


class SnapshotTest(unittest.TestCase):
    """以两份不同内容的微型 ZIP 验证同轮发布和失败边界。"""

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.build = siwc.Build(123, 1, "7" * 40)
        self.run = {
            "id": 123,
            "run_attempt": 1,
            "head_sha": self.build.commit,
            "head_branch": siwc.BRANCH,
            "repository": {"full_name": siwc.REPO},
            "head_repository": {"full_name": siwc.REPO},
            "event": "push",
            "path": siwc.WORKFLOW,
            "status": "completed",
            "conclusion": "success",
        }
        self.jobs = [
            {"name": n, "conclusion": "success"}
            for n in (
                "Rolling quota on SQLite, MySQL and PostgreSQL (linux/amd64)",
                "Test and package linux/amd64",
                "Test and package linux/arm64",
            )
        ]
        self.items = []
        for index, arch in enumerate(siwc.ARCHES, 1):
            path = self.root / self.build.filename(arch)
            inner = path.stem + ".tar.gz"
            content = arch.encode()
            with zipfile.ZipFile(path, "x") as z:
                for name in ("NOTICE", "LICENSE", "THIRD-PARTY-LICENSES.md"):
                    z.writestr(name, b"license")
                z.writestr(
                    "SOURCE.txt",
                    f"Image: new-api-siwc:v1.0.0-rc.53-siwc.777777777777-{arch}\n"
                    f"Source: {siwc.URL}/tree/{self.build.commit}\n",
                )
                z.writestr(inner, content)
                z.writestr(inner + ".sha256", f"{hashlib.sha256(content).hexdigest()}  {inner}\n")
            self.items.append(
                {
                    "id": index,
                    "name": f"new-api-siwc-linux-{arch}-{self.build.commit}",
                    "size_in_bytes": path.stat().st_size,
                    "expired": False,
                    "digest": "sha256:" + hashlib.sha256(path.read_bytes()).hexdigest(),
                    "workflow_run": {
                        "id": 123,
                        "head_sha": self.build.commit,
                        "head_branch": siwc.BRANCH,
                        "repository_id": 5,
                        "head_repository_id": 5,
                    },
                }
            )
        self.draft = None
        self.uploads = []
        api = patch.object(siwc, "api", self.api)
        self.addCleanup(api.stop)
        api.start()
        gh = patch.object(siwc, "gh", self.upload)
        self.addCleanup(gh.stop)
        gh.start()

    def api(self, path, method="GET", data=None):
        """模拟发布前后的标签和草稿可见性，确保不会写入其他接口。"""
        if path == "actions/runs/123":
            return self.run
        if path == f"actions/runs/123/attempts/{self.run['run_attempt']}/jobs?per_page=100":
            return {"jobs": self.jobs}
        if path == "actions/runs/123/artifacts?per_page=100":
            return {"total_count": len(self.items), "artifacts": self.items}
        if path.startswith("git/matching-refs/tags/"):
            if not self.draft or self.draft["draft"]:
                return []
            return [
                {
                    "ref": "refs/tags/" + self.build.tag,
                    "object": {"type": "commit", "sha": self.build.commit},
                }
            ]
        if path.startswith("releases?"):
            return [self.draft] if self.draft else []
        if path == "releases" and method == "POST":
            self.assertTrue(data["draft"] and data["prerelease"])
            self.assertIsNone(self.draft)
            self.draft = dict(data, assets=[], id=51, html_url="fixture")
        elif path == "releases/51" and method == "PATCH":
            self.assertEqual(data, {"draft": False, "prerelease": True, "make_latest": "false"})
            self.assertEqual(len(self.draft["assets"]), 4)
            self.draft.update(data)
        elif path not in ("releases/51", "releases/tags/" + self.build.tag):
            self.fail(path)
        return self.draft

    def upload(self, command, action, tag, filename, *args):
        """仅模拟草稿增量上传；拒绝删除、替换和意外命令。"""
        self.assertEqual((command, action, tag), ("release", "upload", self.build.tag))
        self.assertNotIn("--clobber", args)
        self.assertTrue(self.draft["draft"])
        file = Path(filename)
        self.uploads.append(file.name)
        self.draft["assets"].append(
            {
                "id": len(self.uploads),
                "name": file.name,
                "state": "uploaded",
                "digest": "sha256:" + hashlib.sha256(file.read_bytes()).hexdigest(),
                "size": file.stat().st_size,
            }
        )

    def test_complete_resume_and_fetch(self):
        files = self.build.prepare(self.root, [self.root])
        manifest = json.loads((self.root / "snapshot.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest["images"]["arm64"]["artifact_id"], 2)
        self.build.publish(files)
        self.build.publish(files)
        self.assertEqual(self.uploads, list(files))
        self.draft["draft"] = True
        self.draft["assets"].pop()
        self.build.publish(files)
        self.assertEqual(self.uploads, [*files, "SHA256SUMS"])
        original, checksum = files[self.build.filename("arm64")]
        dest = self.root / "new.zip"
        with patch.object(
            siwc, "download", lambda _, path: path.write_bytes(original.read_bytes())
        ):
            self.build.fetch("arm64", dest, checksum)
        self.assertEqual(dest.read_bytes(), original.read_bytes())
        dest.write_bytes(b"keep")
        with self.assertRaises(ValueError):
            self.build.fetch("arm64", dest, checksum)
        self.assertEqual(dest.read_bytes(), b"keep")

    def test_running_matrix_does_not_mix_attempts(self):
        """重跑必须取得同代双包，不能从首轮补齐缺少的架构。"""
        self.build = siwc.Build(123, 2, self.build.commit)
        self.run.update(run_attempt=2, status="in_progress", conclusion=None)
        env = {
            "GITHUB_ACTIONS": "true",
            "GITHUB_REPOSITORY": siwc.REPO,
            "GITHUB_JOB": "snapshot",
            "GITHUB_RUN_ID": "123",
            "GITHUB_RUN_ATTEMPT": "2",
            "GITHUB_SHA": self.build.commit,
            "GITHUB_REF": "refs/heads/siwc/rc53-compat",
            "GITHUB_WORKFLOW_REF": "loverto/new-api/.github/workflows/siwc-build.yml@refs/heads/siwc/rc53-compat",
        }
        with patch.dict(os.environ, env, clear=True):
            self.items.append(dict(self.items[0], id=3, name=self.items[0]["name"] + "-r2"))
            with self.assertRaisesRegex(ValueError, "exactly one artifact"):
                self.build.artifacts()
            self.items.append(dict(self.items[1], id=4, name=self.items[1]["name"] + "-r2"))
            stage = self.root / "stage"
            stage.mkdir()
            with patch.object(siwc, "download", self.download):
                files = self.build.prepare(stage, [])
            self.build.publish(files)
            self.assertEqual(self.draft["tag_name"], "siwc/snapshot-123.2-777777777777")

    def download(self, endpoint, path):
        """从指定代次的两个 ID 返回各自的原包。"""
        arch = {"actions/artifacts/3/zip": "amd64", "actions/artifacts/4/zip": "arm64"}[endpoint]
        path.write_bytes((self.root / self.build.filename(arch)).read_bytes())

    def test_download_media_types(self):
        """两种 GitHub API 的协商规则不同，验证真实下载函数构造的请求。"""
        for endpoint, accept in [
            ("actions/artifacts/3/zip", "application/vnd.github+json"),
            ("releases/assets/4", "application/octet-stream"),
        ]:
            with self.subTest(endpoint=endpoint), patch.object(siwc, "gh") as cli:
                siwc.download(endpoint, self.root / endpoint.split("/")[0])
                args = cli.call_args.args
                self.assertEqual(args[args.index("-H") + 1], f"Accept: {accept}")
                self.assertEqual(args[-1], f"repos/loverto/new-api/{endpoint}")

    def test_conflict_does_not_replace_assets(self):
        files = self.build.prepare(self.root, [self.root])
        self.build.publish(files)
        self.draft["draft"] = True
        self.draft["assets"][0]["digest"] = "sha256:" + "0" * 64
        with self.assertRaisesRegex(ValueError, "asset conflict"):
            self.build.publish(files)
        self.assertTrue(self.draft["draft"])
        self.assertEqual(self.uploads, list(files))

    def test_foreign_run_failed_gate_and_incomplete_pair(self):
        self.run["conclusion"] = "failure"
        with self.assertRaisesRegex(ValueError, "did not succeed"):
            self.build.artifacts()
        self.run["status"] = "in_progress"
        with patch.dict(os.environ, {}, clear=True):
            with self.assertRaisesRegex(ValueError, "not this snapshot"):
                self.build.artifacts()
        self.run.update(status="completed", conclusion="success")
        self.jobs[-1]["conclusion"] = "skipped"
        with self.assertRaisesRegex(ValueError, "missing successful gate"):
            self.build.artifacts()
        self.jobs[-1]["conclusion"] = "success"
        self.items[-1]["workflow_run"]["id"] += 1
        with self.assertRaisesRegex(ValueError, "invalid or expired"):
            self.build.artifacts()
        self.items.pop()
        with self.assertRaisesRegex(ValueError, "exactly one artifact"):
            self.build.artifacts()
        self.assertIsNone(self.draft)

    def test_private_file_never_included(self):
        path = self.root / self.build.filename("amd64")
        with zipfile.ZipFile(path, "a") as z:
            z.writestr("local-notes.txt", "local")
        self.items[0].update(
            size_in_bytes=path.stat().st_size,
            digest="sha256:" + hashlib.sha256(path.read_bytes()).hexdigest(),
        )
        with self.assertRaisesRegex(ValueError, "unexpected ZIP contents"):
            self.build.prepare(self.root, [self.root])
        self.assertIsNone(self.draft)
