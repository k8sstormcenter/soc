#!/usr/bin/env python3
"""Seed E2E namespaces and Secrets over stdin with Server-Side Apply.

Keeps credentials out of process argv (/proc/*/cmdline), avoids shell eval/xtrace,
omits kubectl.kubernetes.io/last-applied-configuration annotations via --server-side,
and registers base64-encoded forms with GitHub Actions log masking beforehand.
"""

import base64
import json
import os
import subprocess
import sys


def b64(raw: str) -> str:
    encoded = base64.b64encode(raw.encode("utf-8")).decode("ascii")
    if os.environ.get("GITHUB_ACTIONS") == "true" and encoded:
        print(f"::add-mask::{encoded}", flush=True)
    return encoded


def dockerconfig_b64(username: str, token: str) -> str:
    auth = b64(f"{username}:{token}")
    cfg = json.dumps(
        {"auths": {"https://index.docker.io/v1/": {"auth": auth}}},
        separators=(",", ":"),
    )
    return b64(cfg)


def namespace_manifest(name: str) -> dict:
    return {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": name}}


def secret_manifest(namespace: str, name: str, secret_type: str, data: dict) -> dict:
    return {
        "apiVersion": "v1",
        "kind": "Secret",
        "metadata": {"name": name, "namespace": namespace},
        "type": secret_type,
        "data": data,
    }


def main() -> int:
    mode = os.environ.get("PIXIE_MODE", "external").strip() or "external"
    required = ["ENTLEIN_PULL_TOKEN", "TANZEEE_PULL_TOKEN"]
    if mode != "standalone-pem":
        required.extend(["PIXIE_DEPLOY_KEY", "PIXIE_API_KEY"])

    missing = [k for k in required if not os.environ.get(k, "").strip()]
    if missing:
        joined = ", ".join(missing)
        print(f"::error::Missing required repository secrets: {joined}", file=sys.stderr)
        return 1

    entlein_dockercfg = dockerconfig_b64("entlein", os.environ["ENTLEIN_PULL_TOKEN"].strip())
    tanzeee_dockercfg = dockerconfig_b64("tanzeee", os.environ["TANZEEE_PULL_TOKEN"].strip())

    items = [
        namespace_manifest("honey"),
        namespace_manifest("pl"),
        secret_manifest(
            "honey",
            "duckling-pull",
            "kubernetes.io/dockerconfigjson",
            {".dockerconfigjson": entlein_dockercfg},
        ),
        secret_manifest(
            "honey",
            "dx-pull",
            "kubernetes.io/dockerconfigjson",
            {".dockerconfigjson": tanzeee_dockercfg},
        ),
        secret_manifest(
            "pl",
            "adaptive-export-pull",
            "kubernetes.io/dockerconfigjson",
            {".dockerconfigjson": tanzeee_dockercfg},
        ),
    ]

    if mode != "standalone-pem":
        ch_dsn = os.environ.get(
            "AE_CLICKHOUSE_DSN",
            "ingest_writer@clickhouse-forensic-soc-db.clickhouse.svc.cluster.local:9440/forensic_db",
        )
        items.extend(
            [
                secret_manifest(
                    "pl",
                    "pl-deploy-secrets",
                    "Opaque",
                    {"deploy-key": b64(os.environ["PIXIE_DEPLOY_KEY"].strip())},
                ),
                secret_manifest(
                    "pl",
                    "pl-adaptive-export-secrets",
                    "Opaque",
                    {
                        "pixie-api-key": b64(os.environ["PIXIE_API_KEY"].strip()),
                        "clickhouse-dsn": base64.b64encode(ch_dsn.encode("utf-8")).decode("ascii"),
                    },
                ),
            ]
        )

    doc = {"apiVersion": "v1", "kind": "List", "items": items}
    payload = json.dumps(doc).encode("utf-8")

    subprocess.run(
        ["kubectl", "apply", "--server-side", "--field-manager=soc-e2e-seed", "-f", "-"],
        input=payload,
        check=True,
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
