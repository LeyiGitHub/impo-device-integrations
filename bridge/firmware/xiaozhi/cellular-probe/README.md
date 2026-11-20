# 临时 RAM 诊断

仅用于已识别的Cube MAC BA26F4，UART1 TX12/RX11。运行前确认原绑定，RAM程序结束后通过ROM read-mac/hard-reset回到Flash应用；不写Flash、NVS、APN、SIM或eFuse。

```sh
bash firmware/xiaozhi/cellular-probe/build.sh
.impo-devices/xiaozhi/tooling/idf-python/bin/python firmware/xiaozhi/cellular-probe/run.py <新的私有证据名>
```

只通过runner的load-ram入口执行，IDF构建输出的通用flash提示不适用于RAM镜像。runner拒绝旧于源码的镜像、占用串口、错误设备或缺少原绑定；捕获脱敏字段到私有证据后硬复位。程序临时中断当前设备会话，因此先结束问答。

当前probe采用已实测的原生AT TCP并在ESP侧验证TLS域名/证书链，再发不带凭据的HEAD /。只占用初始未用的socket，并在结束时关闭该socket。型号、SIM就绪、注册、CSQ和有无IP允许记录；不输出IMEI/ICCID/APN。PPP探测代码保留为失败样本参考，当前probe不调用它；能力查询列出PPP不代表数据模式可用。

TLS诊断启用与正式SDK一致的交叉签名验证；链/域名必须通过。无RTC时间的日期策略沿用SDK；RAM程序没有RF/ADC/I2S用户，显式启用硬件熵源后再做TLS。有限RAM仅保留常用证书与曲线，正式Impo镜像保持其完整信任库。原生TCP成功、HTTPS404或RAM诊断通过都不等于完整Impo语音接入通过。
