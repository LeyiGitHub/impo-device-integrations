# 版本附件：SDK、镜像与完整资源

固定版本：[v2026.11.20](https://github.com/LeyiGitHub/impo-device-integrations/releases/tag/v2026.11.20)。仓库中放可阅读源码，Release 保存完整工程材料和较大的二进制。

| 附件 | 内容 | 使用位置 |
| --- | --- | --- |
| `impo-device-integrations-source-v2026.11.20.tar.gz` | 本仓库重组源码快照与说明 | 解压到工作目录；不含 `.git` 与引导工作流 |
| `IMPO-Hardware-DevKit-20261119.zip` | 已校验的完整主包：源码、生成资源、官方 SDK、Git bundle、参考固件、桥接容器与记录 | `tools/restore_resources.py --archive /path/to/主包.zip` |
| `ARCS-SDK-motutu-48a611fe.zip` | 摩突突应用固定版本配套 ARCS SDK 核心 | `listenai/motutu/source/` |
| `ARCS-SDK-ls26-76ce8f9b.zip` | 聆思参考应用配套 ARCS SDK 核心 | `listenai/reference-source/` |
| `ESP-IDF-v6.0.1-local-source-cache.tar.gz` | ESP-IDF 6.0.1 本地源码与组件缓存 | 自选 SDK 目录 |
| `SHA256SUMS.txt` | 本次 Release 所有人工上传附件的摘要 | 下载后核对 |

私有仓库附件需要先登录有权限的账号。下载方式可用浏览器，也可用已登录的 GitHub CLI：

```sh
gh release download v2026.11.20 --repo LeyiGitHub/impo-device-integrations --dir downloads
cd downloads
shasum -a 256 -c SHA256SUMS.txt
```

固件适用范围和摘要在 [firmware/](firmware/)。桥接容器是 Linux amd64 的 `docker save` 文件，完整主包还原后为 `artifacts/container/wangdaozhang-0.3.6-linux-amd64.docker.tar.gz`：

```sh
docker load -i artifacts/container/wangdaozhang-0.3.6-linux-amd64.docker.tar.gz
docker run --rm --network none --platform linux/amd64 \
  impo-handoff/wangdaozhang:0.3.6-20261119 --help
```

公共基础镜像构建入口：

```sh
docker build -f artifacts/container/Dockerfile.portable \
  -t impo-wangdaozhang:source bridge
```

此公共入口尚未在本次整理中完整重建验证。已有导出镜像代表固定部署制品；桥接工作区快照可能含其他设备的增量，分别保留来源。固件与 SDK 的实际工具链/资源要求见 [SDK README](../sdk/README.md)。
