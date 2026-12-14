package main
import("context"; "crypto/tls"; "net/http"; "os"; "testing"; "github.com/gorilla/websocket")
func TestDomesticRelayLive(t *testing.T) {
 if os.Getenv("IMPO_ROUTE_LIVE_TEST") != "1" {t.Skip("explicit unauthenticated probe only")}
 c,e:=dialGateway(context.Background(),"tcp","gadgets.impo.ai:443");if e!=nil{t.Fatal(e)}
 s:=c.(*tls.Conn).ConnectionState();t.Logf("peer=%s SNI=%s verified_chains=%d",c.RemoteAddr(),s.ServerName,len(s.VerifiedChains));c.Close()
 response,e:=client.Get("https://gadgets.impo.ai/health");if e!=nil{t.Fatal(e)};defer response.Body.Close()
 if response.StatusCode!=200{t.Fatal(response.Status)};t.Log("API health",response.Status)
 d:=websocket.Dialer{NetDialTLSContext:dialGateway}
 ws,resp,e:=d.Dial("wss://"+gatewayTLSName+"/v1/noise",http.Header{})
 if ws!=nil{ws.Close();t.Log("WebSocket upgrade accepted; no Noise/register sent");return}
 if resp==nil{t.Fatal(e)};defer resp.Body.Close();t.Log("WebSocket unauthenticated response",resp.Status)
 if resp.StatusCode!=401 && resp.StatusCode!=400 && resp.StatusCode!=403 {t.Fatal(e)}
}
