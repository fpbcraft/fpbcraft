package service

import (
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
