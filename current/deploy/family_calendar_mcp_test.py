"""Render the MCP replacement for the existing test calendar (same Deployment/PVC)."""
import json
import hashlib
from pathlib import Path

root = Path(__file__).resolve().parents[1]
name = "impo-family-calendar"
host = "gateway-test.dbpi.cloud"
labels = {"app":name}
meta = {"name":name, "namespace":"test","labels":labels}
code = {f:(root/"impo_devices"/f).read_text() for f in ("family_calendar.py","calendar_mcp.py")}
cm = name+"-mcp-"+hashlib.sha256(json.dumps(code).encode()).hexdigest()[:12]
config = {"apiVersion":"v1","kind":"ConfigMap","metadata":dict(meta,name=cm),"immutable":True,"data":code}
container = {
    "name":"calendar","image":"lifelikecloud-dev-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/impo-xiaowei@sha256:238ab0980a93e1046f688dbc73c487fc02c1989d4890afd71bf027310aef5355",
    "workingDir":"/opt/impo","command":["python","-m","impo_devices.calendar_mcp"],
    "env":[{"name":k,"value":v} for k,v in {"CALENDAR_STATE":"/state","CALENDAR_PRIMARY":"meijing","CALENDAR_BIND":"0.0.0.0","CALENDAR_ORIGIN":"https://"+host}.items()]+[
        {"name":"CALENDAR_ACCESS","valueFrom":{"secretKeyRef":{"name":name+"-mcp","key":"access"}}}],
    "readinessProbe":{"httpGet":{"path":"/impo-family-calendar/healthz","port":8778}},
    "resources":{"requests":{"cpu":"25m","memory":"48Mi"},"limits":{"cpu":"100m","memory":"128Mi"}},
    "securityContext":{"allowPrivilegeEscalation":False,"capabilities":{"drop":["ALL"]}},
    "volumeMounts":[{"name":"state","mountPath":"/state"}]+[{"name":"code","mountPath":"/opt/impo/impo_devices/"+f,"subPath":f,"readOnly":True} for f in code],
}
pod = {"automountServiceAccountToken":False,"securityContext":{"runAsNonRoot":True,"runAsUser":10001,"runAsGroup":10001,"fsGroup":10001},
       "imagePullSecrets":[{"name":"acr-pull-secret"}],"containers":[container],
       "volumes":[{"name":"code","configMap":{"name":cm}},{"name":"state","persistentVolumeClaim":{"claimName":name}}]}
dep = {"apiVersion":"apps/v1","kind":"Deployment","metadata":meta,"spec":{"replicas":1,"strategy":{"type":"Recreate"},
       "selector":{"matchLabels":labels},"template":{"metadata":{"labels":labels},"spec":pod}}}
svc = {"apiVersion":"v1","kind":"Service","metadata":meta,"spec":{"selector":labels,"ports":[{"port":8778,"targetPort":8778}]}}
annotations = {"alb.ingress.kubernetes.io/"+k:v for k,v in {
    "listen-ports":'[{"HTTPS":443}]',"healthcheck-enabled":"true","healthcheck-path":"/impo-family-calendar/healthz",
    "healthcheck-httpcode":"http_2xx","healthcheck-method":"GET","order":"1"}.items()}
ing = {"apiVersion":"networking.k8s.io/v1","kind":"Ingress","metadata":dict(meta,annotations=annotations),
       "spec":{"ingressClassName":"alb","tls":[{"hosts":[host]}],"rules":[{"host":host,"http":{"paths":[{
       "path":"/impo-family-calendar/mcp","pathType":"Exact","backend":{"service":{"name":name,"port":{"number":8778}}}}]}}]}}
print(json.dumps({"apiVersion":"v1","kind":"List","items":[config,dep,svc,ing]}))
