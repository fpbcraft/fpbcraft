package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStatusStates(t *testing.T) {
	now:=time.Now()
	running:=CraftyStatus{Connected:true,State:"running"}
	stopped:=CraftyStatus{Connected:true,State:"stopped"}
	for _,tt:=range []struct{name,mode,expected string; crafty CraftyStatus; ready bool; age time.Duration; want string}{
		{"online","maintenance","running",running,true,0,"online"},
		{"manual","maintenance","running",stopped,false,0,"maintenance"},
		{"offline","auto","offline",stopped,false,0,"offline"},
		{"crash","auto","running",stopped,false,0,"unavailable"},
		{"starting","auto","starting",running,false,time.Minute,"starting"},
		{"restart","auto","restarting",stopped,false,time.Minute,"restarting"},
		{"timeout","auto","starting",running,false,21*time.Minute,"unavailable"},
		{"unknown","auto","",CraftyStatus{},false,0,"unavailable"},
		{"ping failure","auto","running",running,false,0,"unavailable"},
	}{
		t.Run(tt.name,func(t *testing.T){
			in:=statusIntent{Settings:ServerStatusSettings{Mode:tt.mode},Expected:tt.expected,Since:now.Add(-tt.age)}
			if got:=deriveServerState(in,tt.crafty,tt.ready,now);got!=tt.want{t.Fatalf("got %s, want %s",got,tt.want)}
		})
	}
}

func TestGateFallbackPreservesRoute(t *testing.T){
	payload:=`config:
  bind: 0.0.0.0:25565
  lite:
    enabled: true
    routes:
    - host: "*"
      backend: 127.0.0.1:25566
      proxyProtocol: false
      cachePingTTL: -1s
      fallback:
        motd: old
        players:
          max: 20
          online: 0
    - host: other
      backend: 127.0.0.1:25567
      fallback:
        motd: untouched
`
	settings:=defaultStatusSettings()
	got,changed,err:=setGateFallback(payload,settings,"Offline","new message")
	if err!=nil||!changed{t.Fatalf("%v %v",changed,err)}
	for _,want:=range []string{"new message","name: Offline","protocol: -1","untouched","proxyProtocol: false","cachePingTTL: -1s","max: 20"}{
		if !strings.Contains(got,want){t.Fatalf("missing %q in %s",want,got)}
	}
	_,changed,err=setGateFallback(got,settings,"Offline","new message")
	if err!=nil||changed{t.Fatalf("idempotence failed: %v %v",changed,err)}
	settings.Backend="127.0.0.1:25599"
	if _,_,err=setGateFallback(payload,settings,"Offline","new message");err==nil{t.Fatal("wrong backend accepted")}
}

func TestStatusRejectsNonLoopback(t *testing.T){
	settings:=defaultStatusSettings()
	settings.GateURL="http://192.168.0.31:8080"
	if validateStatusSettings(settings)==nil{t.Fatal("nonloopback accepted")}
	settings=defaultStatusSettings()
	settings.Backend="example.com:25566"
	if validateStatusSettings(settings)==nil{t.Fatal("external backend accepted")}
}

func TestGateRPCVersionedFallback(t *testing.T) {
	const payload = "config:\n  lite:\n    enabled: true\n    routes:\n    - host: '*'\n      backend: 127.0.0.1:25566\n      proxyProtocol: false\n"
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		calls++
		w.Header().Set("Content-Type","application/json")
		switch r.URL.Path {
		case gateRPC+"GetConfig":
			_ = json.NewEncoder(w).Encode(map[string]string{"payload":payload,"version":"current"})
		case gateRPC+"ApplyConfig":
			var req struct {Config string `json:"config"`; IfMatch string `json:"ifMatch"`; Persist bool `json:"persist"`}
			if err:=json.NewDecoder(r.Body).Decode(&req);err!=nil {t.Error(err)}
			if req.IfMatch!="current" || req.Persist || !strings.Contains(req.Config,"Maintenance") || !strings.Contains(req.Config,"proxyProtocol: false") {t.Errorf("unexpected request: %+v",req)}
			_ = json.NewEncoder(w).Encode(map[string]string{"version":"next"})
		default:
			t.Errorf("unexpected path: %s",r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	settings:=defaultStatusSettings()
	settings.GateURL=srv.URL
	if err:=updateGateFallback(context.Background(),settings,"Maintenance","Maintenance");err!=nil {t.Fatal(err)}
	if calls!=2 {t.Fatalf("expected read and apply; got %d",calls)}
}
