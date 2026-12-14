package main

import (
    "bytes"
    "context"
    "net/url"
    "testing"
    "time"
)

func TestFetchRejectsUnsupportedInputsBeforeDownload(t *testing.T) {
    for _, raw := range []string{"http://example.com/test.mp3", "file:///etc/passwd", "https://user:secret@example.com/a", "https://example.com:8443/a"} {
        var out bytes.Buffer
        if err := fetchContent(raw, &out, "audio"); err == nil || out.Len() != 0 {
            t.Fatalf("unsupported input accepted")
        }
    }
}

func TestPrivateAddressesAreNeverDialed(t *testing.T) {
    for _, address := range []string{"127.0.0.1:443", "10.0.0.1:443", "192.168.1.1:443", "169.254.169.254:443", "100.64.0.1:443"} {
        ctx,cancel := context.WithTimeout(context.Background(), time.Second)
        conn,err := dialImage(ctx,"tcp",address)
        cancel()
        if conn != nil { conn.Close(); t.Fatal("non-public destination dialed") }
        if err == nil { t.Fatal("non-public destination accepted") }
    }
}

func TestRedirectURLRules(t *testing.T) {
    parsed,_ := url.Parse("https://example.com/image.webp")
    if !publicImageURL(parsed) { t.Fatal("valid HTTPS source rejected") }
    parsed,_ = url.Parse("https://example.com:80/image.webp")
    if publicImageURL(parsed) { t.Fatal("non-TLS port accepted") }
}
