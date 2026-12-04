package sub

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openxbond/xbond/internal/engine"
	"gopkg.in/yaml.v3"
)

func parseConvertedProxies(t *testing.T, converted []byte) []map[string]any {
	t.Helper()
	var doc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(converted, &doc); err != nil {
		t.Fatalf("failed to unmarshal converted YAML: %v", err)
	}
	return doc.Proxies
}

// Covers real-world universal subscription share links across every supported
// protocol, including XBond's own base64 share links and common airport options
// (allowInsecure, peer, spx, tfo, plugin with unescaped semicolons, port hops).
func TestUniversalShareLinkProtocolsValidateWithCore(t *testing.T) {
	t.Setenv("XBOND_DATA_DIR", t.TempDir())

	vmessJSON := base64.StdEncoding.EncodeToString([]byte(`{
		"v":"2","ps":"VMess-WS","add":"vmess.example.invalid","port":"443",
		"id":"b831381d-6324-4d53-ad4f-8cda48b30811","aid":"0","scy":"auto",
		"net":"ws","type":"none","host":"cdn.example.invalid","path":"/ws?ed=2048",
		"tls":"tls","sni":"sni.example.invalid","alpn":"h2,http/1.1","allowInsecure":true
	}`))
	vmessH2JSON := base64.RawURLEncoding.EncodeToString([]byte(`{
		"v":"2","ps":"VMess-H2","add":"vmess-h2.example.invalid","port":443,
		"id":"b831381d-6324-4d53-ad4f-8cda48b30811","aid":0,"scy":"aes-128-gcm",
		"net":"h2","host":"h2.example.invalid","path":"/h2","tls":"tls"
	}`))
	ssSIP002Cred := base64.RawURLEncoding.EncodeToString([]byte("aes-256-gcm:fixture-pass"))
	ssLegacyBody := base64.StdEncoding.EncodeToString([]byte("chacha20-ietf-poly1305:fixture-pass@ss-legacy.example.invalid:8388"))
	ssrPass := base64.RawURLEncoding.EncodeToString([]byte("fixture-pass"))
	ssrRemarks := base64.RawURLEncoding.EncodeToString([]byte("SSR-Node"))
	ssrObfsParam := base64.RawURLEncoding.EncodeToString([]byte("bing.com"))
	ssrBody := base64.RawURLEncoding.EncodeToString([]byte(
		"ssr.example.invalid:8388:origin:aes-256-cfb:plain:" + ssrPass +
			"/?obfsparam=" + ssrObfsParam + "&remarks=" + ssrRemarks,
	))

	links := []string{
		// XBond-generated VLESS Reality + Trojan WS share links
		"vless://b831381d-6324-4d53-ad4f-8cda48b30811@vless-reality.example.invalid:443?encryption=none&security=reality&sni=github.io&fp=chrome&pbk=ppQ9FwLrLIa0AOrp1WvcyiaQ37vg2WSy_CD4bIdiTUw&sid=6ba85179f3a2b4c5&spx=%2F&flow=xtls-rprx-vision&type=tcp&packetEncoding=xudp#XBond-Reality",
		"trojan://pass%40word@trojan-ws.example.invalid:443?security=tls&sni=ws.example.invalid&type=ws&allowInsecure=1&host=cdn.example.invalid&path=%2Fsocket%3Fed%3D2048#XBond-Trojan-WS",
		// Trojan with peer alias, gRPC, and extra client query flags
		"trojan://fixture-pass@trojan-grpc.example.invalid?peer=grpc.example.invalid&type=grpc&serviceName=tun&alpn=h2&fp=firefox&tfo=1&udp=1#Trojan-gRPC",
		// VLESS over httpupgrade + xhttp
		"vless://b831381d-6324-4d53-ad4f-8cda48b30811@vless-hu.example.invalid:443?encryption=none&security=tls&sni=hu.example.invalid&type=httpupgrade&host=hu.example.invalid&path=%2Fup&insecure=1#VLESS-HTTPUpgrade",
		"vless://b831381d-6324-4d53-ad4f-8cda48b30811@vless-xhttp.example.invalid:443?encryption=none&security=tls&sni=xh.example.invalid&type=xhttp&host=xh.example.invalid&path=%2Fxh&mode=auto#VLESS-XHTTP",
		// VMess v2rayN JSON (WS + H2) and Xray AEAD URI
		"vmess://" + vmessJSON,
		"vmess://" + vmessH2JSON,
		"vmess://b831381d-6324-4d53-ad4f-8cda48b30811@vmess-aead.example.invalid:443?security=tls&sni=aead.example.invalid&type=grpc&serviceName=vmess-grpc&encryption=auto#VMess-AEAD",
		// Shadowsocks SIP002 (with unescaped semicolons in plugin) + legacy base64
		"ss://" + ssSIP002Cred + "@ss-obfs.example.invalid:443/?plugin=obfs-local;obfs=http;obfs-host=bing.com&uot=1#SS-SIP002",
		"ss://" + ssLegacyBody + "#SS-Legacy",
		// ShadowsocksR
		"ssr://" + ssrBody,
		// Hysteria v1
		"hysteria://hy1.example.invalid:443?protocol=udp&auth=fixture-auth&peer=hy1.example.invalid&insecure=1&upmbps=50&downmbps=100&alpn=h3#Hysteria-v1",
		// Hysteria2 / hy2 with port hopping and obfs
		"hy2://fixture-pass@hy2.example.invalid:443,5000-6000/?sni=hy2.example.invalid&insecure=1&obfs=salamander&obfs-password=salamander-pass&alpn=h3#Hysteria2-Hop",
		"hysteria2://user:pass@hy2-mport.example.invalid/?mport=20000-30000&sni=hy2.example.invalid#Hysteria2-MPort",
		// TUIC v5 and v4
		"tuic://b831381d-6324-4d53-ad4f-8cda48b30811:fixture-pass@tuic5.example.invalid:443?congestion_control=bbr&alpn=h3&sni=tuic5.example.invalid&udp_relay_mode=native&allow_insecure=1#TUIC-v5",
		"tuic://fixture-token@tuic4.example.invalid:443?alpn=h3&sni=tuic4.example.invalid&disable_sni=1#TUIC-v4",
		// AnyTLS
		"anytls://fixture-pass@anytls.example.invalid:443?sni=anytls.example.invalid&insecure=1&alpn=h2#AnyTLS-Node",
		// Basic SOCKS5 / HTTPS proxy with explicit port
		"socks5://user:pass@socks.example.invalid:1080#SOCKS5-Node",
		"https://user:pass@http-proxy.example.invalid:8443#HTTPS-Proxy",
	}

	rawList := strings.Join(links, "\r\n")
	// Wrap with MIME-style line-broken Base64, as many universal subscriptions do.
	encoded := base64.StdEncoding.EncodeToString([]byte(rawList))
	mimeBase64 := encoded[:40] + "\n" + encoded[40:120] + "\r\n" + encoded[120:]

	converted, format, _, err := DetectAndConvert([]byte(mimeBase64))
	if err != nil {
		t.Fatalf("universal base64 subscription failed to convert: %v", err)
	}
	if format != engine.FormatClash {
		t.Fatalf("expected clash format, got %q", format)
	}

	proxies := parseConvertedProxies(t, converted)
	if len(proxies) != len(links) {
		t.Fatalf("expected %d converted proxies, got %d", len(links), len(proxies))
	}

	// Spot-check critical fields that third-party converters often drop.
	byName := map[string]map[string]any{}
	for _, p := range proxies {
		byName[p["name"].(string)] = p
	}

	trojanWS := byName["XBond-Trojan-WS"]
	if trojanWS["password"] != "pass@word" {
		t.Fatalf("trojan password not decoded: %v", trojanWS["password"])
	}
	if trojanWS["skip-cert-verify"] != true {
		t.Fatalf("trojan allowInsecure not mapped: %v", trojanWS)
	}
	wsOpts, _ := trojanWS["ws-opts"].(map[string]any)
	headers, _ := wsOpts["headers"].(map[string]any)
	if headers["Host"] != "cdn.example.invalid" || wsOpts["path"] != "/socket" || wsOpts["max-early-data"] != 2048 {
		t.Fatalf("trojan ws-opts malformed: %#v", wsOpts)
	}

	trojanGRPC := byName["Trojan-gRPC"]
	if trojanGRPC["sni"] != "grpc.example.invalid" || trojanGRPC["port"] != 443 {
		t.Fatalf("trojan peer/default port not mapped: %#v", trojanGRPC)
	}

	vlessHU := byName["VLESS-HTTPUpgrade"]
	huOpts, _ := vlessHU["ws-opts"].(map[string]any)
	if vlessHU["network"] != "ws" || huOpts["v2ray-http-upgrade"] != true {
		t.Fatalf("vless httpupgrade must map to ws + v2ray-http-upgrade: %#v", vlessHU)
	}

	hy2Hop := byName["Hysteria2-Hop"]
	if hy2Hop["port"] != 443 || hy2Hop["ports"] != "443,5000-6000" {
		t.Fatalf("hysteria2 port hopping not mapped: %#v", hy2Hop)
	}

	validateWithCore(t, converted)
}

// Real-world universal subscriptions frequently contain duplicate node names,
// unnamed nodes, reserved policy names, informational text lines, stray website
// URLs, and occasional unsupported/broken placeholder rows.
func TestUniversalShareLinkDeduplicatesNamesAndSkipsUnusableRows(t *testing.T) {
	t.Setenv("XBOND_DATA_DIR", t.TempDir())

	raw := strings.Join([]string{
		"# subscription-userinfo: upload=10; download=20; total=500; expire=1900000000",
		"STATUS=🚀↑:1GB,↓:2GB,TOT:500GB",
		"https://airport.example.invalid",
		"https://airport.example.invalid:8443/help",
		"unknown://should-skip@example.invalid:443#Unsupported",
		"trojan://fixture-pass@hk1.example.invalid:443?sni=hk1.example.invalid#HK",
		"trojan://fixture-pass@hk2.example.invalid:443?sni=hk2.example.invalid#HK",
		"trojan://fixture-pass@unnamed.example.invalid:443?sni=unnamed.example.invalid",
		"trojan://fixture-pass@reserved1.example.invalid:443#Proxy",
		"trojan://fixture-pass@reserved2.example.invalid:443#Auto",
		"trojan://fixture-pass@reserved3.example.invalid:443#DIRECT",
	}, "\n")

	converted, format, quota, err := DetectAndConvert([]byte(base64.StdEncoding.EncodeToString([]byte(raw))))
	if err != nil {
		t.Fatalf("mixed universal subscription should import valid nodes: %v", err)
	}
	if format != engine.FormatClash {
		t.Fatalf("expected clash format, got %q", format)
	}
	if quota == nil || quota.TotalBytes != 500 {
		t.Fatalf("expected quota comment preserved from decoded base64, got %+v", quota)
	}

	proxies := parseConvertedProxies(t, converted)
	if len(proxies) != 6 {
		t.Fatalf("expected 6 valid nodes (website links & unsupported scheme skipped), got %d: %#v", len(proxies), proxies)
	}

	seen := map[string]bool{}
	for _, p := range proxies {
		name := p["name"].(string)
		if name == "" || name == "Proxy" || name == "Auto" || name == "DIRECT" {
			t.Fatalf("invalid or reserved node name survived normalization: %q", name)
		}
		if seen[name] {
			t.Fatalf("duplicate node name survived normalization: %q", name)
		}
		seen[name] = true
	}

	validateWithCore(t, converted)
}

func TestBase64WrappedClashYAMLPassesThrough(t *testing.T) {
	t.Setenv("XBOND_DATA_DIR", t.TempDir())

	encoded := base64.StdEncoding.EncodeToString([]byte(clashNodeFixture))
	converted, format, _, err := DetectAndConvert([]byte(encoded))
	if err != nil {
		t.Fatalf("base64-wrapped clash yaml must be detected: %v", err)
	}
	if format != engine.FormatClash {
		t.Fatalf("expected clash format, got %q", format)
	}
	validateWithCore(t, converted)
}

func TestRealWorldQuirksBOMUnescapedCharsShadowrocketWireGuardAndSIP008(t *testing.T) {
	t.Setenv("XBOND_DATA_DIR", t.TempDir())

	// 1. UTF-8 BOM + leading quota comment + base64 payload containing:
	//    - unescaped '%', spaces, pipes, and brackets in #fragment
	//    - unescaped '@' in trojan password
	//    - legacy SS with '@', '?', and '%' inside password
	//    - Shadowrocket-style VMess URI (base64(cipher:uuid@host:port)?...)
	//    - Shadowrocket-style Trojan URI (obfs=websocket + obfsParam + remarks)
	//    - WireGuard share link with IPv4/IPv6 addresses, PSK, MTU, reserved
	legacySS := base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:p@ss?100%word@ss-special.example.invalid:8388"))
	srVMessAuth := base64.RawURLEncoding.EncodeToString([]byte("auto:b831381d-6324-4d53-ad4f-8cda48b30811@sr-vmess.example.invalid:443"))
	wgPriv := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	wgPub := base64.StdEncoding.EncodeToString(make([]byte, 32))
	wgPSK := base64.StdEncoding.EncodeToString(make([]byte, 32))

	quirkyLinks := strings.Join([]string{
		"trojan://p@ssword@trojan-at.example.invalid:443?sni=at.example.invalid#🇭🇰 香港 100%解锁 | [IPLC] 1.5x",
		"trojan://fixture-pass@sr-trojan.example.invalid:443?obfs=websocket&obfsParam=cdn.example.invalid&path=/sr&peer=sr.example.invalid&remarks=SR-Trojan",
		"ss://" + legacySS + "#SS 50%折",
		"vmess://" + srVMessAuth + "?remarks=SR-VMess&obfs=websocket&path=/srws&obfsParam=sr-host.example.invalid&tls=1&peer=sr-sni.example.invalid&allowInsecure=1",
		"wireguard://" + wgPriv + "@wg.example.invalid:51820?address=10.0.0.2/32,fd00::2/128&publickey=" + wgPub + "&presharedkey=" + wgPSK + "&mtu=1280&reserved=1,2,3#WG-Node",
	}, "\n")

	bomCommentAndBase64 := append([]byte{0xEF, 0xBB, 0xBF}, []byte(
		"# subscription-userinfo: upload=5; download=15; total=200; expire=1900000000\n"+
			base64.StdEncoding.EncodeToString([]byte(quirkyLinks)),
	)...)

	converted, format, quota, err := DetectAndConvert(bomCommentAndBase64)
	if err != nil {
		t.Fatalf("quirky universal subscription failed: %v", err)
	}
	if format != engine.FormatClash {
		t.Fatalf("expected clash format, got %q", format)
	}
	if quota == nil || quota.TotalBytes != 200 {
		t.Fatalf("expected quota from header comment before base64, got %+v", quota)
	}
	proxies := parseConvertedProxies(t, converted)
	if len(proxies) != 5 {
		t.Fatalf("expected 5 parsed nodes, got %d: %#v", len(proxies), proxies)
	}
	byName := map[string]map[string]any{}
	for _, p := range proxies {
		byName[p["name"].(string)] = p
	}
	if got := byName["🇭🇰 香港 100%解锁 | [IPLC] 1.5x"]["password"]; got != "p@ssword" {
		t.Fatalf("trojan unescaped '@' password mismatch: %v", got)
	}
	if got := byName["SS 50%折"]["password"]; got != "p@ss?100%word" {
		t.Fatalf("legacy ss special password mismatch: %v", got)
	}
	if got := byName["SR-VMess"]["uuid"]; got != "b831381d-6324-4d53-ad4f-8cda48b30811" {
		t.Fatalf("shadowrocket vmess uuid mismatch: %v", got)
	}
	if byName["SR-Trojan"]["network"] != "ws" {
		t.Fatalf("shadowrocket trojan obfs=websocket not mapped: %#v", byName["SR-Trojan"])
	}
	if byName["WG-Node"]["type"] != "wireguard" || byName["WG-Node"]["ip"] != "10.0.0.2/32" || byName["WG-Node"]["ipv6"] != "fd00::2/128" {
		t.Fatalf("wireguard node malformed: %#v", byName["WG-Node"])
	}
	validateWithCore(t, converted)

	// 2. UTF-8 BOM on sing-box JSON passthrough.
	bomSingBox := append([]byte{0xEF, 0xBB, 0xBF}, []byte(singBoxFixture)...)
	sbConverted, sbFormat, _, err := DetectAndConvert(bomSingBox)
	if err != nil || sbFormat != engine.FormatSingBox {
		t.Fatalf("BOM sing-box JSON must pass through: format=%q err=%v", sbFormat, err)
	}
	validateWithCore(t, sbConverted)

	// 3. SIP008 JSON Shadowsocks universal subscription.
	sip008 := `{
		"version": 1,
		"servers": [
			{
				"id": "1",
				"remarks": "SIP008-HK",
				"server": "sip008.example.invalid",
				"server_port": 8388,
				"password": "fixture-pass",
				"method": "aes-256-gcm",
				"plugin": "obfs-local",
				"plugin_opts": "obfs=http;obfs-host=bing.com"
			}
		]
	}`
	sipConverted, sipFormat, _, err := DetectAndConvert([]byte(sip008))
	if err != nil || sipFormat != engine.FormatClash {
		t.Fatalf("SIP008 JSON failed: format=%q err=%v", sipFormat, err)
	}
	sipProxies := parseConvertedProxies(t, sipConverted)
	if len(sipProxies) != 1 || sipProxies[0]["name"] != "SIP008-HK" || sipProxies[0]["plugin"] != "obfs" {
		t.Fatalf("unexpected SIP008 proxies: %#v", sipProxies)
	}
	validateWithCore(t, sipConverted)
}

func TestUniversalRemoteAutoNamesFromHeaderAndPreservesCustomName(t *testing.T) {
	t.Setenv("XBOND_DATA_DIR", t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename*=UTF-8''%E9%80%9A%E7%94%A8%E6%9C%BA%E5%9C%BA.yaml`)
		_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString([]byte(
			"trojan://fixture-pass@node.example.invalid:443?allowInsecure=1&sni=node.example.invalid#HK-01",
		))))
	}))
	defer srv.Close()

	mgr, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}

	// Unnamed universal subscription adopts server-provided UTF-8 name on update.
	unnamed, err := mgr.AddUniversal(srv.URL+"/unnamed", "", 24, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Update(t.Context(), unnamed.ID, true, ""); err != nil {
		t.Fatalf("update failed: %v", err)
	}
	gotUnnamed, err := mgr.Get(unnamed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotUnnamed.Name != "通用机场" {
		t.Fatalf("expected auto-adopted name %q, got %q", "通用机场", gotUnnamed.Name)
	}

	// Explicitly named universal subscription keeps its user-chosen name.
	named, err := mgr.AddUniversal(srv.URL+"/named", "My Custom Name", 24, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Update(t.Context(), named.ID, true, ""); err != nil {
		t.Fatalf("update failed: %v", err)
	}
	gotNamed, err := mgr.Get(named.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotNamed.Name != "My Custom Name" {
		t.Fatalf("custom name was overwritten: got %q", gotNamed.Name)
	}
}
