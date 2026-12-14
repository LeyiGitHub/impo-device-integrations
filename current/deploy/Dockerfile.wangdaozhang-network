# Build only from a curated source context. Never include .impo-devices/.bridge.
FROM lifelikecloud-dev-acr-registry.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/impo-ls26-adapter@sha256:9de902d9822f12f7a87e96c24cf01ab578ada227bbbf85cad118a7cb6bfe196c
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PATH=/opt/impo-ls26/venv/bin:$PATH
WORKDIR /opt/impo
COPY requirements.txt .
COPY impo_devices ./impo_devices
COPY vendor/impo_gadget_sdk ./vendor/impo_gadget_sdk
RUN python -c "import importlib.metadata as m; assert m.version('cryptography')=='50.0.2'; assert m.version('websockets')=='17.4'; from impo_devices.sdk import sdk_imports; sdk_imports(); import impo_devices.wangdaozhang_network"
USER 10001:10001
ENTRYPOINT ["python", "-m", "impo_devices.wangdaozhang_service"]
CMD ["--config", "/var/lib/impo/devices.json"]
