ARG BUILD_FROM=r.hassbus.com/home-assistant/qemuarm-64-homeassistant:2026.11.3
FROM ${BUILD_FROM}
# Reuse the already-installed, verified HA image and its Python/crypto runtime.
# No configuration, HA tokens or IMPO pairing credentials are part of the image.
WORKDIR /app
COPY impo_devices /app/impo_devices
COPY vendor /app/vendor
ENV PYTHONPATH=/app
ENTRYPOINT []
CMD ["python3", "-u", "-m", "impo_devices.ha_events"]
