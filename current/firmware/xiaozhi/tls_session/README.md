# 原小微固件 TLS 会话恢复实验

2026-11-06。来源为用户提供的 FangEn-xiaozhi/xiaozhi-esp32 工作副本，HEAD aab98abdb3866f16662d448efc656b67275f57e9；该目录大量未提交内容全部留在原处。独立副本位于私有experiments/xiaowei-tls-session，分支codex/xiaowei-tls-session。

## 实现

Cube ML307 的原ModemTls直接调用mbedTLS，因此单开CONFIG_ESP_TLS_CLIENT_SESSION_TICKETS不足。新增按Network实例、完整主机名和端口隔离的4槽RAM缓存，最长10分钟，不保存到Flash、不跨主机共享、不记录密钥或会话内容；mbedtls_ssl_get_session/set_session负责深拷贝和释放。连接仍严格验证证书链和远端域名，未启用0-RTT或重发应用请求；服务端不接受缓存时由正常TLS握手完成协商。TLS1.3的新票据在实际接收事件后更新缓存。

日志resume_offered仅表示已传入缓存，不能代替恢复成功证据。session_id_resumed仅在TLS1.2且服务端返回相同非空Session ID时为1；TLS1.3不凭该值推断结果。握手耗时仍按实际单调时钟记录。TLS恢复不恢复旧WebSocket/session_id或对话历史，每次仍走新hello。

## 硬件构建基线

使用原Cube小微板型，独立config.tls-session.json由官方build.py生成sdkconfig，启用目标开关、普通双WN9；不手改sdkconfig。原目录现有sdkconfig指向Wi-Fi板，不能沿用。当前设备为doc/xiaozhi-build.md记载的原AFE/Cube对照版，因此私有构建取HEAD的AFE实现/头和Cube板文件为硬件基线，原输入右移12与恢复镜像反汇编相符。该基线选择独立保存在证据中，不写回用户源目录。xiaowei.local.json与原镜像身份配置逐项比对一致，并仅在私有副本保留。

ESP-IDF v6.1，版本2.5.3-tls1，仅更新应用0x20000；保持原分区、NVS和已验证双WN9资源。完整原16MiB快照及本轮NVS/OTA备份是恢复依据。不能套用Impo SDK的分区布局或烧录包。

## 验证

目标构建通过。真实mbedTLS4/OpenSSL TLS测试23项通过，含同源跨连接复用、跨主机/Network隔离、服务端拒绝缓存后完整握手、坏证书/错域名拒绝、碎片化及关闭/队列边界；开关关闭后的2项测试通过。Mac测试保留GNU--wrap同等的定向符号重定向，仅替换生产适配器调用，系统库不被替换。测试证书明确使用SHA256和named_curve，未降低校验级别。

全量主机测试尝试178项，2失败/9错误/7跳过；同环境未改源码副本完全相同，主要涉及已有音频/音乐测试、Mac time/noexcept、cJSON依赖及CI临时git提交环境。未把它写成全量通过。TLS专项另行通过。

实物是否写入和连接提速结果见docs/XIAOZHI_TLS_SESSION.md及私有release manifest。首次连接应完整握手，后续同进程同源连接才有缓存；重启后RAM缓存清空。
