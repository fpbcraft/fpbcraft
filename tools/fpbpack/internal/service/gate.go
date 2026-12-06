package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const gateRPC = "/minekube.gate.v1.GateService/"

func gateCall(ctx context.Context, base, method string, input, output any) error {
	body,err := json.Marshal(input)
	if err != nil { return err }
	req,err := http.NewRequestWithContext(ctx,http.MethodPost,base+gateRPC+method,bytes.NewReader(body))
	if err != nil { return err }
	req.Header.Set("Content-Type","application/json")
	req.Header.Set("Connect-Protocol-Version","1")
	client := &http.Client{Timeout:4*time.Second,Transport:&http.Transport{Proxy:nil},CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}
	defer client.CloseIdleConnections()
	res,err := client.Do(req)
	if err != nil { return fmt.Errorf("Gate %s: %w",method,err) }
	defer res.Body.Close()
	if res.StatusCode != 200 {
		var failure struct{ Code string `json:"code"` }
		_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&failure)
		return fmt.Errorf("Gate %s: HTTP %d (%s)",method,res.StatusCode,failure.Code)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(output)
}

func updateGateFallback(ctx context.Context, settings ServerStatusSettings, title,motd string) error {
	var snapshot struct{ Payload string `json:"payload"`; Version string `json:"version"` }
	if err := gateCall(ctx,settings.GateURL,"GetConfig",struct{}{},&snapshot); err != nil { return err }
	if snapshot.Version == "" { return fmt.Errorf("Gate did not return a configuration version") }
	payload, changed, err := setGateFallback(snapshot.Payload,settings,title,motd)
	if err != nil || !changed { return err }
	var result struct{Version string `json:"version"`}
	// Gate performs validation and checks the snapshot version atomically.
	// Persist=false leaves the operator's YAML and other settings untouched.
	return gateCall(ctx,settings.GateURL,"ApplyConfig",map[string]any{"config":payload,"ifMatch":snapshot.Version,"persist":false},&result)
}

func yamlField(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode { return nil }
	for i:=0;i+1<len(node.Content);i+=2 {
		if node.Content[i].Value==key {return node.Content[i+1]}
	}
	return nil
}

func yamlSet(node *yaml.Node,key string,value *yaml.Node) {
	if existing:=yamlField(node,key); existing!=nil { *existing=*value; return }
	node.Content=append(node.Content,&yaml.Node{Kind:yaml.ScalarNode,Tag:"!!str",Value:key},value)
}

func yamlString(s string)*yaml.Node {return &yaml.Node{Kind:yaml.ScalarNode,Tag:"!!str",Value:s}}
func yamlInt(s string)*yaml.Node {return &yaml.Node{Kind:yaml.ScalarNode,Tag:"!!int",Value:s}}
func yamlMapping()*yaml.Node {return &yaml.Node{Kind:yaml.MappingNode,Tag:"!!map"}}
func yamlMatches(node *yaml.Node, target string) bool {
	if node == nil {return false}
	if node.Kind==yaml.ScalarNode {return node.Value==target}
	if node.Kind==yaml.SequenceNode {
		for _,v:=range node.Content {if v.Kind==yaml.ScalarNode && v.Value==target{return true}}
	}
	return false
}

func setGateFallback(payload string, settings ServerStatusSettings,title,motd string)(string,bool,error) {
	var root yaml.Node
	if err:=yaml.Unmarshal([]byte(payload),&root);err!=nil{return "",false,err}
	if len(root.Content)!=1{return "",false,fmt.Errorf("invalid Gate configuration")}
	lite:=yamlField(yamlField(root.Content[0],"config"),"lite")
	enabled:=yamlField(lite,"enabled")
	routes:=yamlField(lite,"routes")
	if enabled==nil || enabled.Value!="true" || routes==nil || routes.Kind!=yaml.SequenceNode{return "",false,fmt.Errorf("Gate Java Lite is not enabled")}
	var route *yaml.Node
	for _,candidate:=range routes.Content {
		if yamlMatches(yamlField(candidate,"host"),settings.RouteHost) {
			if route!=nil{return "",false,fmt.Errorf("multiple Gate routes match the configured host")}
			route=candidate
		}
	}
	if route==nil || !yamlMatches(yamlField(route,"backend"),settings.Backend){return "",false,fmt.Errorf("Gate route host/backend do not match FPBPack settings")}
	backend:=yamlField(route,"backend")
	if backend.Kind==yaml.SequenceNode && len(backend.Content)!=1{return "",false,fmt.Errorf("only a single backend is supported")}
	fallback:=yamlField(route,"fallback")
	if fallback==nil || fallback.Kind!=yaml.MappingNode{fallback=yamlMapping();yamlSet(route,"fallback",fallback)}
	version:=yamlField(fallback,"version")
	if version==nil || version.Kind!=yaml.MappingNode{version=yamlMapping();yamlSet(fallback,"version",version)}
	// Gate can serialize a component as a JSON object rather than legacy text.
	// Compare the exact component when scalar; otherwise normalize the serialized
	// form by letting the API report the unchanged effective version.
	oldMOTD,oldName,oldProtocol:=yamlField(fallback,"motd"),yamlField(version,"name"),yamlField(version,"protocol")
	if oldMOTD!=nil && oldMOTD.Value==motd && oldName!=nil && oldName.Value==title && oldProtocol!=nil && oldProtocol.Value=="-1" {return payload,false,nil}
	yamlSet(fallback,"motd",yamlString(motd))
	yamlSet(version,"name",yamlString(title))
	yamlSet(version,"protocol",yamlInt("-1"))
	out,err:=yaml.Marshal(&root)
	return string(out),err==nil,err
}

func mcVarInt(v int)[]byte{
	var out []byte
	for { b:=byte(v&127);v>>=7;if v!=0{b|=128};out=append(out,b);if v==0{return out} }
}
func mcReadVarInt(r io.ByteReader)(int,error){
	var result int
	for i:=0;i<5;i++ { b,err:=r.ReadByte();if err!=nil{return 0,err};result|=int(b&127)<<(7*i);if b&128==0{return result,nil} }
	return 0,fmt.Errorf("invalid Minecraft VarInt")
}
func mcPacket(payload []byte)[]byte{return append(mcVarInt(len(payload)),payload...)}

func minecraftReady(ctx context.Context,address string)bool{
	host,port,err:=net.SplitHostPort(address);if err!=nil{return false}
	var n int
	if _,err=fmt.Sscanf(port,"%d",&n);err!=nil || n<1 || n>65535{return false}
	conn,err:=(&net.Dialer{}).DialContext(ctx,"tcp",address);if err!=nil{return false}
	defer conn.Close()
	deadline:=time.Now().Add(3*time.Second)
	if d,ok:=ctx.Deadline();ok&&d.Before(deadline){deadline=d}
	_ = conn.SetDeadline(deadline)
	// Minecraft 1.21.1 protocol 767, status state (1), not a login.
	p:=append([]byte{0},mcVarInt(767)...)
	p=append(p,mcVarInt(len(host))...);p=append(p,host...)
	p=binary.BigEndian.AppendUint16(p,uint16(n));p=append(p,1)
	if _,err:=conn.Write(append(mcPacket(p),1,0));err!=nil{return false}
	reader:=bufio.NewReader(conn)
	size,err:=mcReadVarInt(reader);if err!=nil||size<2||size>1<<20{return false}
	buf:=make([]byte,size);if _,err=io.ReadFull(reader,buf);err!=nil{return false}
	packet:=bytes.NewReader(buf)
	id,err:=mcReadVarInt(packet);if err!=nil||id!=0{return false}
	length,err:=mcReadVarInt(packet);if err!=nil||length!=packet.Len(){return false}
	var response struct{Version struct{Protocol int `json:"protocol"`; Name string `json:"name"`} `json:"version"`; Description json.RawMessage `json:"description"`}
	if err=json.NewDecoder(packet).Decode(&response);err!=nil{return false}
	return response.Version.Protocol>0 && strings.TrimSpace(response.Version.Name)!="" && len(response.Description)>0
}
