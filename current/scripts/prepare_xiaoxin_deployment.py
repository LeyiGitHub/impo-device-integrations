#!/usr/bin/env python3
"""Prepare a private, dedicated test-ACK manifest from Xiaoxin's own state."""
import argparse
import base64
import json
from pathlib import Path
import re

BASE = "impo-xiaoxin"
NODE = "cn-hangzhou.10.20.2.164"
NAMESPACE = "test"
LABELS = {"app.kubernetes.io/name": BASE}

SEED = '''import os,pathlib,shutil
root=pathlib.Path('/var/lib/impo')
if root.is_symlink():raise RuntimeError('unsafe_state_volume')
for name in ('bootstrap','runtime','tls'):
 p=root/name
 if p.is_symlink():raise RuntimeError('unsafe_state_directory')
 p.mkdir(mode=0o700,exist_ok=True)
 os.chmod(p,0o700);os.chown(p,10001,10001)
for source in pathlib.Path('/seed').iterdir():
 if source.name.startswith('..'):continue
 prefix,filename=source.name.split('--',1)
 if prefix not in ('bootstrap','runtime','tls') or '/' in filename:raise RuntimeError('invalid_seed')
 target=root/prefix/filename
 if target.is_symlink():raise RuntimeError('unsafe_state_file')
 if not target.exists():
  shutil.copyfile(source,target);os.chmod(target,0o600);os.chown(target,10001,10001)
os.chmod(root,0o700);os.chown(root,10001,10001)
print('Dedicated state prepared; existing files preserved.')
'''


def metadata(name=BASE, namespace=True):
    return {"name": name, "labels": LABELS, **({"namespace": NAMESPACE} if namespace else {})}


def prepare(state_root, image):
    if not re.fullmatch(r"lifelikecloud-dev-acr-registry-vpc\.cn-hangzhou\.cr\.aliyuncs\.com/lifelikecloud-dev/impo-xiaoxin@sha256:[0-9a-f]{64}", image):
        raise ValueError("verified_development_image_digest_required")
    root = Path(state_root)
    selected = {"bootstrap": ["bootstrap.json", "endpoints.json", "mode.json"],
                "runtime": ["identity.json", "pairing.json", "xiaoxin-scope.json", "media-token.json"],
                "tls": ["server.crt", "server.key"]}
    data = {}
    for directory, names in selected.items():
        for name in names:
            path = root / directory / name
            if path.is_symlink() or path.stat().st_mode & 0o077:
                raise ValueError("private_seed_file_required")
            data[directory + "--" + name] = base64.b64encode(path.read_bytes()).decode()
    scope = json.loads((root / "runtime/xiaoxin-scope.json").read_text())
    if scope.get("scope") != "xiaoxin-ec800m-v1":
        raise ValueError("dedicated_xiaoxin_scope_required")
    node_affinity = {"required": {"nodeSelectorTerms": [{"matchExpressions": [
        {"key": "kubernetes.io/hostname", "operator": "In", "values": [NODE]}]}]}}
    items = [{"apiVersion": "v1", "kind": "Secret", "metadata": metadata(BASE + "-seed"),
              "type": "Opaque", "immutable": True, "data": data},
             {"apiVersion": "v1", "kind": "PersistentVolume", "metadata": metadata(BASE + "-state", False),
              "spec": {"capacity": {"storage": "1Gi"}, "volumeMode": "Filesystem",
                       "accessModes": ["ReadWriteOnce"], "persistentVolumeReclaimPolicy": "Retain",
                       "storageClassName": "", "nodeAffinity": node_affinity,
                       "hostPath": {"path": "/var/lib/impo-xiaoxin-state-" + scope["product_id"][:8],
                                    "type": "DirectoryOrCreate"}}},
             {"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": metadata(BASE + "-state"),
              "spec": {"accessModes": ["ReadWriteOnce"], "volumeName": BASE + "-state", "storageClassName": "",
                       "resources": {"requests": {"storage": "1Gi"}}}}]
    probe = {"httpGet": {"path": "/impo-xiaoxin/healthz", "port": 8770, "scheme": "HTTPS"},
             "periodSeconds": 10, "timeoutSeconds": 3, "failureThreshold": 6}
    pod = {"automountServiceAccountToken": False, "imagePullSecrets": [{"name": "acr-pull-secret"}],
           "nodeSelector": {"kubernetes.io/hostname": NODE}, "terminationGracePeriodSeconds": 30,
           "securityContext": {"runAsUser": 10001, "runAsGroup": 10001, "runAsNonRoot": True,
                               "fsGroup": 10001, "seccompProfile": {"type": "RuntimeDefault"}},
           "initContainers": [{"name": "seed-state", "image": image,
               "command": ["/opt/impo-ls26/venv/bin/python", "-c", SEED],
               "securityContext": {"runAsUser": 0, "runAsGroup": 0, "runAsNonRoot": False,
                    "allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
                    "capabilities": {"drop": ["ALL"], "add": ["CHOWN", "FOWNER", "DAC_OVERRIDE"]}},
               "resources": {"requests": {"cpu": "20m", "memory": "32Mi"},
                             "limits": {"cpu": "100m", "memory": "128Mi"}},
               "volumeMounts": [{"name": "state", "mountPath": "/var/lib/impo"},
                                {"name": "seed", "mountPath": "/seed", "readOnly": True}]}],
           "containers": [{"name": "bridge", "image": image, "ports": [{"containerPort": 8770}],
               "securityContext": {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
                                   "capabilities": {"drop": ["ALL"]}},
               "env": [{"name": "PYTHONDONTWRITEBYTECODE", "value": "1"}],
               "resources": {"requests": {"cpu": "100m", "memory": "128Mi"},
                             "limits": {"cpu": "200m", "memory": "512Mi"}},
               "startupProbe": {**probe, "failureThreshold": 30},
               "readinessProbe": probe, "livenessProbe": probe,
               "volumeMounts": [{"name": "state", "mountPath": "/var/lib/impo"},
                                {"name": "tmp", "mountPath": "/tmp"}]}],
           "volumes": [{"name": "state", "persistentVolumeClaim": {"claimName": BASE + "-state"}},
                       {"name": "seed", "secret": {"secretName": BASE + "-seed", "defaultMode": 256}},
                       {"name": "tmp", "emptyDir": {"sizeLimit": "64Mi"}}]}
    items.append({"apiVersion": "apps/v1", "kind": "Deployment", "metadata": metadata(),
        "spec": {"replicas": 1, "strategy": {"type": "Recreate"}, "revisionHistoryLimit": 2,
                 "selector": {"matchLabels": LABELS}, "template": {"metadata": {"labels": LABELS}, "spec": pod}}})
    items.append({"apiVersion": "v1", "kind": "Service", "metadata": metadata(),
        "spec": {"type": "ClusterIP", "selector": LABELS, "ports": [{"port": 8770, "targetPort": 8770}]}})
    annotations = {"alb.ingress.kubernetes.io/backend-protocol": "https",
        "alb.ingress.kubernetes.io/healthcheck-connect-port": "8770",
        "alb.ingress.kubernetes.io/healthcheck-enabled": "true",
        "alb.ingress.kubernetes.io/healthcheck-httpcode": "http_2xx",
        "alb.ingress.kubernetes.io/healthcheck-method": "GET",
        "alb.ingress.kubernetes.io/healthcheck-path": "/impo-xiaoxin/healthz",
        "alb.ingress.kubernetes.io/healthcheck-protocol": "HTTPS",
        "alb.ingress.kubernetes.io/listen-ports": '[{"HTTPS":443}]',
        "alb.ingress.kubernetes.io/order": "1", "alb.ingress.kubernetes.io/ssl-redirect": "false"}
    items.append({"apiVersion": "networking.k8s.io/v1", "kind": "Ingress",
        "metadata": {**metadata(), "annotations": annotations},
        "spec": {"ingressClassName": "alb", "tls": [{"hosts": ["gateway-test.dbpi.cloud"]}],
            "rules": [{"host": "gateway-test.dbpi.cloud", "http": {"paths": [{
                "path": "/impo-xiaoxin/", "pathType": "Prefix",
                "backend": {"service": {"name": BASE, "port": {"number": 8770}}}}]}}]}})
    return {"apiVersion": "v1", "kind": "List", "items": items}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state-root", required=True)
    parser.add_argument("--image", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    output = Path(args.output)
    if output.exists():
        raise ValueError("existing_deployment_record_preserved")
    value = prepare(args.state_root, args.image)
    output.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n")
    output.chmod(0o600)
    print(json.dumps({"objects_prepared": len(value["items"]), "namespace": NAMESPACE,
                      "credentials_printed": False, "applied": False}))
