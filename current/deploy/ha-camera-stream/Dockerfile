FROM scratch
COPY go2rtc /go2rtc
COPY ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY LICENSE.go2rtc /LICENSE.go2rtc
COPY NOTICE.go2rtc /NOTICE.go2rtc
ENTRYPOINT ["/go2rtc"]
CMD ["-config", "/data/go2rtc.yaml"]
