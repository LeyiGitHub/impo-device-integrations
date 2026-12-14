"""Render the calendar-only test manifests using the existing pinned Python/SDK image."""
import hashlib
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
NAME = "impo-family-calendar"
IMAGE = ("lifelikecloud-dev-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/"
         "impo-xiaowei@sha256:238ab0980a93e1046f688dbc73c487fc02c1989d4890afd71bf027310aef5355")
source = (ROOT / "impo_devices/family_calendar.py").read_text()
config_name = NAME + "-" + hashlib.sha256(source.encode()).hexdigest()[:12]
labels = {"app": NAME}
meta = {"name": NAME, "namespace": "test", "labels": labels}
config = {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {**meta, "name": config_name},
          "immutable": True, "data": {"family_calendar.py": source}}
claim = {"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": meta,
         "spec": {"storageClassName": "alicloud-disk-topology-alltype", "accessModes": ["ReadWriteOnce"],
                  "resources": {"requests": {"storage": "20Gi"}}}}
pod = {
    "automountServiceAccountToken": False,
    "securityContext": {"runAsUser": 10001, "runAsGroup": 10001, "fsGroup": 10001, "runAsNonRoot": True},
    "imagePullSecrets": [{"name": "acr-pull-secret"}],
    "initContainers": [{
        "name": "initialize-pairing", "image": IMAGE,
        "command": ["python", "-c", """
from pathlib import Path
import os
os.umask(0o077)
state = Path('/state')
if not (state / '.initialized').exists():
    for name in ('identity.json', 'pairing.json'):
        tmp = state / (name + '.tmp')
        tmp.write_bytes((Path('/bootstrap') / name).read_bytes())
        tmp.replace(state / name)
    (state / '.initialized').touch()
"""],
        "resources": {"requests": {"cpu": "25m", "memory": "32Mi"},
                      "limits": {"cpu": "100m", "memory": "64Mi"}},
        "volumeMounts": [{"name": "state", "mountPath": "/state"},
                         {"name": "bootstrap", "mountPath": "/bootstrap", "readOnly": True}],
    }],
    "containers": [{
        "name": "calendar", "image": IMAGE, "workingDir": "/opt/impo",
        "command": ["python", "-m", "impo_devices.family_calendar", "--state-dir", "/state", "serve"],
        "resources": {"requests": {"cpu": "25m", "memory": "48Mi"},
                      "limits": {"cpu": "100m", "memory": "128Mi"}},
        "securityContext": {"allowPrivilegeEscalation": False, "capabilities": {"drop": ["ALL"]}},
        "volumeMounts": [{"name": "code", "mountPath": "/opt/impo/impo_devices/family_calendar.py",
                          "subPath": "family_calendar.py", "readOnly": True},
                         {"name": "state", "mountPath": "/state"}],
    }],
    "volumes": [{"name": "bootstrap", "secret": {"secretName": NAME + "-pairing"}},
                {"name": "code", "configMap": {"name": config_name}},
                {"name": "state", "persistentVolumeClaim": {"claimName": NAME}}],
}
deployment = {"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta,
              "spec": {"replicas": 1, "strategy": {"type": "Recreate"},
                       "selector": {"matchLabels": labels}, "template": {"metadata": {"labels": labels}, "spec": pod}}}
print(json.dumps({"apiVersion": "v1", "kind": "List", "items": [config, claim, deployment]}))
