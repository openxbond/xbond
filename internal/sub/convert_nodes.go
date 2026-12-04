package sub

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/metacubex/mihomo/adapter"
	"github.com/openxbond/xbond/internal/engine"
	"gopkg.in/yaml.v3"
)

// defaultGroups is the standard Proxy/Auto pair for node lists without
// upstream policy, matching the shape share-link imports always produced.
func defaultGroups(tags []string) []map[string]any {
	members := make([]any, 0, len(tags)+1)
	members = append(members, "Auto")
	for _, tag := range tags {
		members = append(members, tag)
	}
	return []map[string]any{
		{"name": "Proxy", "type": "select", "proxies": members},
		{"name": "Auto", "type": "url-test", "proxies": toAnySlice(tags), "url": "https://www.gstatic.com/generate_204", "interval": 300},
	}
}

func toAnySlice(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// buildClashFromProxies wraps a node list into a runnable Clash document.
// Empty, duplicate, or reserved policy names are normalized deterministically
// so real-world universal subscriptions with repeated or unnamed nodes import
// cleanly instead of failing the whole list.
func buildClashFromProxies(proxies []map[string]any) ([]byte, error) {
	if len(proxies) == 0 {
		return nil, fmt.Errorf("no usable nodes found")
	}
	used := map[string]bool{
		"Proxy": true,
		"Auto":  true,
	}
	for _, name := range engine.ReservedAllPolicies() {
		used[name] = true
	}
	tags := make([]string, 0, len(proxies))
	for _, proxy := range proxies {
		name := normalizeNodeName(proxy, used)
		proxy["name"] = name
		used[name] = true
		tags = append(tags, name)
	}
	doc := map[string]any{
		"proxies":      proxies,
		"proxy-groups": defaultGroups(tags),
		"rules":        []any{"MATCH,Proxy"},
	}
	return yaml.Marshal(doc)
}

func normalizeNodeName(proxy map[string]any, used map[string]bool) string {
	base, _ := proxy["name"].(string)
	base = strings.TrimSpace(base)
	if base == "" {
		server, _ := proxy["server"].(string)
		port := proxy["port"]
		if server != "" && port != nil {
			base = fmt.Sprintf("%s:%v", server, port)
		} else if server != "" {
			base = server
		} else {
			base = "node"
		}
	}
	if !used[base] {
		return base
	}
	for suffix := 1; ; suffix++ {
		candidate := fmt.Sprintf("%s-%02d", base, suffix)
		if !used[candidate] {
			return candidate
		}
	}
}

// validateParsedProxy checks a converted proxy map against mihomo's own proxy
// parser before admitting it to the generated Clash document. Errors are
// sanitized so node credentials never leak into error messages or logs.
func validateParsedProxy(proxy map[string]any) error {
	probe := maps.Clone(proxy)
	if name, _ := probe["name"].(string); strings.TrimSpace(name) == "" {
		probe["name"] = "probe"
	}
	parsed, err := adapter.ParseProxy(probe)
	if err != nil {
		scheme, _ := proxy["type"].(string)
		if scheme == "" {
			return fmt.Errorf("invalid share-link parameters")
		}
		return fmt.Errorf("invalid %s share-link parameters", scheme)
	}
	_ = parsed.Close()
	return nil
}

// parseSIP008 converts Shadowsocks SIP008 JSON subscriptions
// (`{"version": 1, "servers": [...]}`) into Clash YAML.
func parseSIP008(trimmed []byte) ([]byte, bool, error) {
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false, nil
	}
	var doc struct {
		Servers []map[string]any `json:"servers"`
	}
	if err := json.Unmarshal(trimmed, &doc); err != nil || doc.Servers == nil {
		return nil, false, nil
	}
	var proxies []map[string]any
	for _, item := range doc.Servers {
		server := stringField(item["server"])
		port, err := anyToPort(item["server_port"])
		cipher := stringField(item["method"])
		password := stringField(item["password"])
		if server == "" || err != nil || cipher == "" || password == "" {
			continue
		}
		proxy := map[string]any{
			"type":     "ss",
			"name":     nodeNameOrHost(stringField(item["remarks"]), server, port),
			"server":   server,
			"port":     port,
			"cipher":   cipher,
			"password": password,
			"udp":      true,
		}
		if plugin := stringField(item["plugin"]); plugin != "" {
			pluginSpec := plugin
			if opts := stringField(item["plugin_opts"]); opts != "" {
				pluginSpec += ";" + opts
			}
			applySSPlugin(proxy, pluginSpec)
		}
		if err := validateParsedProxy(proxy); err != nil {
			continue
		}
		proxies = append(proxies, proxy)
	}
	if len(proxies) == 0 {
		return nil, true, fmt.Errorf("SIP008 subscription contains no usable servers")
	}
	converted, err := buildClashFromProxies(proxies)
	return converted, true, err
}

// parseProxyURI parses a single universal share link into a mihomo proxy map.
// Every error returned is credential-free (never echoes the raw URI, password,
// UUID, or upstream query values).
func parseProxyURI(text string) (map[string]any, error) {
	core, fragment := splitShareLinkFragment(text)
	scheme, body, found := strings.Cut(core, "://")
	if !found {
		return nil, fmt.Errorf("invalid share link")
	}
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	switch scheme {
	case "trojan":
		return parseTrojanURI(core, fragment)
	case "vless":
		return parseVShareURI(core, fragment, "vless")
	case "vmess":
		return parseVMessURI(core, body, fragment)
	case "ss":
		return parseShadowsocksURI(core, body, fragment)
	case "ssr":
		return parseShadowsocksRURI(body, fragment)
	case "hysteria":
		return parseHysteriaURI(core, fragment)
	case "hysteria2", "hy2":
		return parseHysteria2URI(core, fragment)
	case "tuic":
		return parseTUICURI(core, fragment)
	case "anytls":
		return parseAnyTLSURI(core, fragment)
	case "wireguard", "wg":
		return parseWireGuardURI(core, fragment)
	case "socks", "socks5", "socks5h", "http", "https":
		return parseBasicProxyURI(core, fragment, scheme)
	default:
		return nil, fmt.Errorf("unsupported share-link protocol")
	}
}

func parseTrojanURI(core, fragment string) (map[string]any, error) {
	parsed, err := parseLenientShareURL(core)
	if err != nil || parsed.User == nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid trojan share link")
	}
	password := userinfoCredential(parsed.User)
	if password == "" {
		return nil, fmt.Errorf("missing trojan credential")
	}
	port, err := parsePort(parsed.Port(), 443)
	if err != nil {
		return nil, fmt.Errorf("invalid share-link port")
	}
	query := parseQueryLenient(parsed.RawQuery)

	proxy := map[string]any{
		"type":     "trojan",
		"name":     nodeNameOrHost(firstNonEmpty(fragment, query.Get("remarks")), parsed.Hostname(), port),
		"server":   parsed.Hostname(),
		"port":     port,
		"password": password,
		"udp":      true,
	}

	if sni := firstNonEmpty(query.Get("sni"), query.Get("peer")); sni != "" {
		proxy["sni"] = sni
	}
	if parseTruthyBool(query.Get("allowInsecure")) || parseTruthyBool(query.Get("insecure")) {
		proxy["skip-cert-verify"] = true
	}
	if alpn := splitCSV(query.Get("alpn")); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	if fp := query.Get("fp"); fp != "" {
		proxy["client-fingerprint"] = fp
	}
	if pcs := query.Get("pcs"); pcs != "" {
		proxy["fingerprint"] = pcs
	}
	if pbk := query.Get("pbk"); pbk != "" {
		proxy["reality-opts"] = map[string]any{
			"public-key": pbk,
			"short-id":   query.Get("sid"),
		}
		if _, hasFP := proxy["client-fingerprint"]; !hasFP {
			proxy["client-fingerprint"] = "chrome"
		}
	}

	network := strings.ToLower(query.Get("type"))
	if network == "" && strings.EqualFold(query.Get("obfs"), "websocket") {
		network = "ws"
	}
	switch network {
	case "", "tcp", "raw", "original":
	case "ws", "httpupgrade":
		proxy["network"] = "ws"
		wsOpts := map[string]any{}
		wsHost := firstNonEmpty(query.Get("host"), extractObfsParamHost(query.Get("obfsParam")))
		applyWSOpts(wsOpts, query.Get("path"), wsHost, query.Get("ed"), query.Get("eh"), network == "httpupgrade")
		proxy["ws-opts"] = wsOpts
	case "grpc":
		proxy["network"] = "grpc"
		grpcOpts := map[string]any{}
		if svc := firstNonEmpty(query.Get("serviceName"), query.Get("path")); svc != "" {
			grpcOpts["grpc-service-name"] = svc
		}
		proxy["grpc-opts"] = grpcOpts
	default:
		return nil, fmt.Errorf("unsupported trojan transport")
	}

	return proxy, nil
}

// parseVShareURI parses Xray standard VLESS or VMessAEAD share links.
func parseVShareURI(core, fragment, scheme string) (map[string]any, error) {
	parsed, err := parseLenientShareURL(core)
	if err != nil {
		return nil, fmt.Errorf("invalid %s share link", scheme)
	}
	if parsed.User == nil && parsed.Host != "" {
		if decodedHost, decErr := decodeBase64Any(parsed.Host); decErr == nil && strings.Contains(string(decodedHost), "@") {
			if reparsed, parseErr := parseLenientShareURL(scheme + "://" + string(decodedHost)); parseErr == nil {
				parsed.User = reparsed.User
				parsed.Host = reparsed.Host
			}
		}
	}
	if parsed.User == nil || parsed.User.Username() == "" || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid %s share link", scheme)
	}
	query := parseQueryLenient(parsed.RawQuery)
	security := strings.ToLower(query.Get("security"))
	tlsEnabled := security == "tls" || security == "xtls" || security == "reality" ||
		parseTruthyBool(query.Get("tls")) || query.Get("pbk") != ""
	defaultPort := 80
	if tlsEnabled {
		defaultPort = 443
	}
	port, err := parsePort(parsed.Port(), defaultPort)
	if err != nil {
		return nil, fmt.Errorf("invalid share-link port")
	}

	proxy := map[string]any{
		"type":   scheme,
		"name":   nodeNameOrHost(firstNonEmpty(fragment, query.Get("remarks")), parsed.Hostname(), port),
		"server": parsed.Hostname(),
		"port":   port,
		"uuid":   parsed.User.Username(),
		"udp":    true,
	}

	if tlsEnabled {
		proxy["tls"] = true
		if fp := query.Get("fp"); fp != "" {
			proxy["client-fingerprint"] = fp
		} else if security == "reality" || query.Get("pbk") != "" {
			proxy["client-fingerprint"] = "chrome"
		}
		if alpn := splitCSV(query.Get("alpn")); len(alpn) > 0 {
			proxy["alpn"] = alpn
		}
		if pcs := query.Get("pcs"); pcs != "" {
			proxy["fingerprint"] = pcs
		}
		if parseTruthyBool(query.Get("allowInsecure")) || parseTruthyBool(query.Get("insecure")) {
			proxy["skip-cert-verify"] = true
		}
	} else {
		proxy["tls"] = false
	}

	if sni := firstNonEmpty(query.Get("sni"), query.Get("peer")); sni != "" {
		proxy["servername"] = sni
	}
	if pbk := query.Get("pbk"); pbk != "" {
		realityOpts := map[string]any{
			"public-key": pbk,
			"short-id":   query.Get("sid"),
		}
		if value := query.Get("support-x25519mlkem768"); value != "" {
			if enabled, boolErr := strconv.ParseBool(value); boolErr == nil {
				realityOpts["support-x25519mlkem768"] = enabled
			}
		}
		proxy["reality-opts"] = realityOpts
	}

	switch strings.ToLower(query.Get("packetEncoding")) {
	case "none":
	case "packet":
		proxy["packet-addr"] = true
	default:
		proxy["xudp"] = true
	}

	network := strings.ToLower(query.Get("type"))
	if network == "" && strings.EqualFold(query.Get("obfs"), "websocket") {
		network = "ws"
	}
	if network == "" || network == "raw" {
		network = "tcp"
	}
	headerType := strings.ToLower(query.Get("headerType"))
	if network == "tcp" && headerType == "http" {
		network = "http"
	} else if network == "http" {
		network = "h2"
	}

	switch network {
	case "tcp":
		proxy["network"] = "tcp"
	case "http":
		proxy["network"] = "http"
		httpOpts := map[string]any{"path": []string{"/"}}
		if path := query.Get("path"); path != "" {
			httpOpts["path"] = []string{path}
		}
		if method := query.Get("method"); method != "" {
			httpOpts["method"] = method
		}
		if host := query.Get("host"); host != "" {
			httpOpts["headers"] = map[string]any{"Host": []string{host}}
		}
		proxy["http-opts"] = httpOpts
	case "h2":
		proxy["network"] = "h2"
		h2Opts := map[string]any{"path": "/"}
		if path := query.Get("path"); path != "" {
			h2Opts["path"] = path
		}
		if host := query.Get("host"); host != "" {
			h2Opts["host"] = []string{host}
		}
		proxy["h2-opts"] = h2Opts
	case "ws", "httpupgrade":
		proxy["network"] = "ws"
		wsOpts := map[string]any{}
		wsHost := firstNonEmpty(query.Get("host"), extractObfsParamHost(query.Get("obfsParam")))
		applyWSOpts(wsOpts, query.Get("path"), wsHost, query.Get("ed"), query.Get("eh"), network == "httpupgrade")
		proxy["ws-opts"] = wsOpts
	case "grpc":
		proxy["network"] = "grpc"
		grpcOpts := map[string]any{}
		if svc := firstNonEmpty(query.Get("serviceName"), query.Get("path")); svc != "" {
			grpcOpts["grpc-service-name"] = svc
		}
		proxy["grpc-opts"] = grpcOpts
	case "xhttp", "splithttp":
		proxy["network"] = "xhttp"
		xhttpOpts := map[string]any{}
		if path := query.Get("path"); path != "" {
			xhttpOpts["path"] = path
		}
		if host := query.Get("host"); host != "" {
			xhttpOpts["host"] = host
		}
		if mode := query.Get("mode"); mode != "" {
			xhttpOpts["mode"] = mode
		}
		if extra := query.Get("extra"); extra != "" {
			var extraMap map[string]any
			if json.Unmarshal([]byte(extra), &extraMap) == nil {
				applyXHTTPExtra(extraMap, xhttpOpts)
			}
		}
		proxy["xhttp-opts"] = xhttpOpts
	default:
		return nil, fmt.Errorf("unsupported %s transport", scheme)
	}

	if scheme == "vless" {
		if flow := query.Get("flow"); flow != "" {
			proxy["flow"] = strings.ToLower(flow)
		}
		if encryption := query.Get("encryption"); encryption != "" {
			proxy["encryption"] = encryption
		}
	} else {
		proxy["alterId"] = anyToInt(firstNonEmpty(query.Get("alterId"), query.Get("aid")), 0)
		cipher := query.Get("encryption")
		if cipher == "" {
			cipher = "auto"
		}
		proxy["cipher"] = cipher
	}

	return proxy, nil
}

func parseVMessURI(core, body, fragment string) (map[string]any, error) {
	// 1. Classic v2rayN Base64-encoded JSON payload.
	if decoded, err := decodeBase64Any(body); err == nil {
		var values map[string]any
		if json.Unmarshal(decoded, &values) == nil && values != nil {
			return parseVMessJSON(values, fragment)
		}
	}

	// 2. Shadowrocket-style URI: vmess://base64(cipher:uuid@host:port)?remarks=...&obfs=websocket&...
	if beforeQuery, rawQuery, hasQuery := strings.Cut(body, "?"); hasQuery && !strings.Contains(beforeQuery, "@") {
		if decoded, err := decodeBase64Any(strings.TrimSuffix(beforeQuery, "/")); err == nil {
			if proxy, ok, srErr := parseShadowrocketVMess(string(decoded), rawQuery, fragment); ok {
				return proxy, srErr
			}
		}
	}

	// 3. Xray VMessAEAD URI: vmess://uuid@host:port?...#name
	return parseVShareURI(core, fragment, "vmess")
}

func parseShadowrocketVMess(decodedAuth, rawQuery, fragment string) (map[string]any, bool, error) {
	at := strings.LastIndex(decodedAuth, "@")
	if at < 0 {
		return nil, false, nil
	}
	credPart, hostPort := decodedAuth[:at], decodedAuth[at+1:]
	cipher, uuid, hasColon := strings.Cut(credPart, ":")
	if !hasColon || uuid == "" {
		return nil, false, nil
	}
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil || host == "" {
		return nil, true, fmt.Errorf("invalid vmess share link")
	}
	port, err := parsePort(portStr, 0)
	if err != nil {
		return nil, true, fmt.Errorf("invalid share-link port")
	}
	query := parseQueryLenient(rawQuery)
	if cipher == "" {
		cipher = "auto"
	}

	proxy := map[string]any{
		"type":    "vmess",
		"name":    nodeNameOrHost(firstNonEmpty(fragment, query.Get("remarks")), host, port),
		"server":  host,
		"port":    port,
		"uuid":    uuid,
		"alterId": anyToInt(firstNonEmpty(query.Get("alterId"), query.Get("aid")), 0),
		"cipher":  cipher,
		"udp":     true,
		"xudp":    true,
		"tls":     false,
	}

	if parseTruthyBool(query.Get("tls")) || parseTruthyBool(query.Get("over-tls")) ||
		strings.EqualFold(query.Get("security"), "tls") {
		proxy["tls"] = true
	}
	if sni := firstNonEmpty(query.Get("peer"), query.Get("sni")); sni != "" {
		proxy["servername"] = sni
	}
	if parseTruthyBool(query.Get("allowInsecure")) || parseTruthyBool(query.Get("insecure")) {
		proxy["skip-cert-verify"] = true
	}
	if alpn := splitCSV(query.Get("alpn")); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	if fp := query.Get("fp"); fp != "" {
		proxy["client-fingerprint"] = fp
	}

	obfs := strings.ToLower(firstNonEmpty(query.Get("obfs"), query.Get("type")))
	switch obfs {
	case "", "none", "tcp":
	case "websocket", "ws", "httpupgrade":
		proxy["network"] = "ws"
		wsOpts := map[string]any{}
		wsHost := firstNonEmpty(query.Get("host"), extractObfsParamHost(query.Get("obfsParam")))
		applyWSOpts(wsOpts, query.Get("path"), wsHost, query.Get("ed"), query.Get("eh"), obfs == "httpupgrade")
		proxy["ws-opts"] = wsOpts
	case "grpc":
		proxy["network"] = "grpc"
		grpcOpts := map[string]any{}
		if svc := firstNonEmpty(query.Get("serviceName"), query.Get("path")); svc != "" {
			grpcOpts["grpc-service-name"] = svc
		}
		proxy["grpc-opts"] = grpcOpts
	case "h2", "http":
		proxy["network"] = "h2"
		h2Opts := map[string]any{"path": "/"}
		if path := query.Get("path"); path != "" {
			h2Opts["path"] = path
		}
		if h := firstNonEmpty(query.Get("host"), extractObfsParamHost(query.Get("obfsParam"))); h != "" {
			h2Opts["host"] = []string{h}
		}
		proxy["h2-opts"] = h2Opts
	default:
		return nil, true, fmt.Errorf("unsupported vmess transport")
	}

	return proxy, true, nil
}

func parseVMessJSON(values map[string]any, fragment string) (map[string]any, error) {
	server := stringField(values["add"])
	uuid := stringField(values["id"])
	port, err := anyToPort(values["port"])
	if server == "" || uuid == "" || err != nil {
		return nil, fmt.Errorf("invalid vmess share link")
	}

	name := firstNonEmpty(stringField(values["ps"]), fragment)
	if name == "" {
		name = fmt.Sprintf("%s:%d", server, port)
	}
	cipher := firstNonEmpty(stringField(values["scy"]), stringField(values["cipher"]), "auto")
	alterID := anyToInt(values["aid"], 0)

	proxy := map[string]any{
		"type":    "vmess",
		"name":    name,
		"server":  server,
		"port":    port,
		"uuid":    uuid,
		"alterId": alterID,
		"cipher":  cipher,
		"udp":     true,
		"xudp":    true,
		"tls":     false,
	}

	tlsVal := strings.ToLower(stringField(values["tls"]))
	if tlsVal == "tls" || tlsVal == "1" || tlsVal == "true" {
		proxy["tls"] = true
	}
	if sni := firstNonEmpty(stringField(values["sni"]), stringField(values["servername"])); sni != "" {
		proxy["servername"] = sni
	}
	if alpn := splitCSV(stringField(values["alpn"])); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	if fp := stringField(values["fp"]); fp != "" {
		proxy["client-fingerprint"] = fp
	}
	if parseTruthyBool(stringField(values["skip-cert-verify"])) ||
		parseTruthyBool(stringField(values["allowInsecure"])) ||
		parseTruthyBool(stringField(values["insecure"])) {
		proxy["skip-cert-verify"] = true
	}

	network := strings.ToLower(stringField(values["net"]))
	headerType := strings.ToLower(stringField(values["type"]))
	if (network == "" || network == "tcp") && headerType == "http" {
		network = "http"
	} else if network == "http" {
		network = "h2"
	}
	host := stringField(values["host"])
	path := stringField(values["path"])

	switch network {
	case "", "tcp":
	case "http":
		proxy["network"] = "http"
		httpOpts := map[string]any{"path": []string{"/"}}
		if path != "" {
			httpOpts["path"] = []string{path}
		}
		if host != "" {
			httpOpts["headers"] = map[string]any{"Host": []string{host}}
		}
		proxy["http-opts"] = httpOpts
	case "h2":
		proxy["network"] = "h2"
		h2Opts := map[string]any{"path": "/"}
		if path != "" {
			h2Opts["path"] = path
		}
		if host != "" {
			h2Opts["host"] = []string{host}
		}
		proxy["h2-opts"] = h2Opts
	case "ws", "httpupgrade":
		proxy["network"] = "ws"
		wsOpts := map[string]any{}
		applyWSOpts(wsOpts, path, host, "", "", network == "httpupgrade")
		proxy["ws-opts"] = wsOpts
	case "grpc":
		proxy["network"] = "grpc"
		grpcOpts := map[string]any{}
		if svc := firstNonEmpty(path, stringField(values["serviceName"])); svc != "" {
			grpcOpts["grpc-service-name"] = svc
		}
		proxy["grpc-opts"] = grpcOpts
	default:
		return nil, fmt.Errorf("unsupported vmess transport")
	}

	return proxy, nil
}

func parseShadowsocksURI(core, body, fragment string) (map[string]any, error) {
	var host, cipher, password, rawQuery string
	var port int

	// Legacy SS format encodes "method:password@host:port" inside base64.
	// Split directly on LastIndex("@") + Index(":") instead of rebuilding a URL
	// so passwords containing '@', '?', '#', or '%' never break parsing.
	if !strings.Contains(body, "@") {
		encodedPart, queryPart, _ := strings.Cut(body, "?")
		rawQuery = queryPart
		decoded, err := decodeBase64Any(strings.TrimSuffix(encodedPart, "/"))
		if err != nil {
			return nil, fmt.Errorf("invalid ss share link")
		}
		decodedStr := string(decoded)
		if beforeFrag, innerFrag, hasInnerFrag := strings.Cut(decodedStr, "#"); hasInnerFrag {
			decodedStr = beforeFrag
			if fragment == "" {
				fragment = lenientUnescape(innerFrag)
			}
		}
		at := strings.LastIndex(decodedStr, "@")
		if at < 0 {
			return nil, fmt.Errorf("invalid ss share link")
		}
		var ok bool
		cipher, password, ok = strings.Cut(decodedStr[:at], ":")
		if !ok {
			return nil, fmt.Errorf("invalid ss credential")
		}
		hostPort := decodedStr[at+1:]
		if beforeQ, innerQ, hasInnerQ := strings.Cut(hostPort, "?"); hasInnerQ {
			hostPort = beforeQ
			if rawQuery == "" {
				rawQuery = innerQ
			}
		}
		hostPort = strings.TrimSuffix(hostPort, "/")
		var portStr string
		host, portStr, err = net.SplitHostPort(hostPort)
		if err != nil || host == "" {
			return nil, fmt.Errorf("invalid ss endpoint")
		}
		port, err = parsePort(portStr, 0)
		if err != nil {
			return nil, fmt.Errorf("invalid share-link port")
		}
	} else {
		parsed, err := parseLenientShareURL(core)
		if err != nil || parsed.User == nil || parsed.Hostname() == "" {
			return nil, fmt.Errorf("invalid ss share link")
		}
		host = parsed.Hostname()
		port, err = parsePort(parsed.Port(), 0)
		if err != nil {
			return nil, fmt.Errorf("invalid share-link port")
		}
		rawQuery = parsed.RawQuery

		if pass, hasPass := parsed.User.Password(); hasPass {
			cipher = parsed.User.Username()
			password = pass
		} else {
			decoded, decErr := decodeBase64Any(parsed.User.Username())
			if decErr != nil {
				return nil, fmt.Errorf("invalid ss credential")
			}
			var ok bool
			cipher, password, ok = strings.Cut(string(decoded), ":")
			if !ok {
				return nil, fmt.Errorf("invalid ss credential")
			}
		}
	}

	if cipher == "" || password == "" {
		return nil, fmt.Errorf("missing ss credential")
	}

	proxy := map[string]any{
		"type":     "ss",
		"name":     nodeNameOrHost(fragment, host, port),
		"server":   host,
		"port":     port,
		"cipher":   cipher,
		"password": password,
		"udp":      true,
	}

	query := parseQueryLenient(rawQuery)
	if parseTruthyBool(query.Get("udp-over-tcp")) || parseTruthyBool(query.Get("uot")) {
		proxy["udp-over-tcp"] = true
	}
	if plugin := query.Get("plugin"); plugin != "" {
		applySSPlugin(proxy, plugin)
	}
	return proxy, nil
}

func applySSPlugin(proxy map[string]any, plugin string) {
	parts := strings.Split(plugin, ";")
	pluginName := strings.TrimSpace(parts[0])
	opts := map[string]string{}
	hasTLS := false
	for _, item := range parts[1:] {
		k, v, ok := strings.Cut(item, "=")
		k = strings.TrimSpace(k)
		if !ok {
			if strings.EqualFold(k, "tls") {
				hasTLS = true
			}
			continue
		}
		opts[k] = strings.TrimSpace(v)
	}
	switch {
	case strings.Contains(pluginName, "obfs"):
		proxy["plugin"] = "obfs"
		pluginOpts := map[string]any{}
		if mode := opts["obfs"]; mode != "" {
			pluginOpts["mode"] = mode
		}
		if host := opts["obfs-host"]; host != "" {
			pluginOpts["host"] = host
		}
		proxy["plugin-opts"] = pluginOpts
	case strings.Contains(pluginName, "v2ray-plugin"):
		proxy["plugin"] = "v2ray-plugin"
		pluginOpts := map[string]any{
			"mode": firstNonEmpty(opts["mode"], opts["obfs"], "websocket"),
			"tls":  hasTLS || parseTruthyBool(opts["tls"]),
		}
		if host := firstNonEmpty(opts["host"], opts["obfs-host"]); host != "" {
			pluginOpts["host"] = host
		}
		if path := opts["path"]; path != "" {
			pluginOpts["path"] = path
		}
		proxy["plugin-opts"] = pluginOpts
	}
}

func parseShadowsocksRURI(body, fragment string) (map[string]any, error) {
	decoded, err := decodeBase64Any(body)
	if err != nil {
		return nil, fmt.Errorf("invalid ssr share link")
	}
	before, after, _ := strings.Cut(string(decoded), "/?")
	parts := strings.Split(before, ":")
	if len(parts) < 6 {
		return nil, fmt.Errorf("invalid ssr share link")
	}
	// IPv6 addresses contain colons, so take the last five fields from the right.
	n := len(parts)
	host := strings.Trim(strings.Join(parts[:n-5], ":"), "[]")
	port, err := parsePort(parts[n-5], 0)
	if host == "" || err != nil {
		return nil, fmt.Errorf("invalid ssr endpoint")
	}
	protocol := parts[n-4]
	method := parts[n-3]
	obfs := parts[n-2]
	passBytes, err := decodeBase64Any(parts[n-1])
	if err != nil {
		return nil, fmt.Errorf("invalid ssr credential")
	}

	query := parseQueryLenient(after)
	remarks := firstNonEmpty(decodeBase64String(query.Get("remarks")), fragment)
	proxy := map[string]any{
		"type":     "ssr",
		"name":     nodeNameOrHost(remarks, host, port),
		"server":   host,
		"port":     port,
		"cipher":   method,
		"password": string(passBytes),
		"obfs":     obfs,
		"protocol": protocol,
		"udp":      true,
	}
	if obfsParam := decodeBase64String(query.Get("obfsparam")); obfsParam != "" {
		proxy["obfs-param"] = obfsParam
	}
	if protoParam := decodeBase64String(query.Get("protoparam")); protoParam != "" {
		proxy["protocol-param"] = protoParam
	}
	return proxy, nil
}

func parseHysteriaURI(core, fragment string) (map[string]any, error) {
	parsed, err := parseLenientShareURL(core)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid hysteria share link")
	}
	port, err := parsePort(parsed.Port(), 443)
	if err != nil {
		return nil, fmt.Errorf("invalid share-link port")
	}
	query := parseQueryLenient(parsed.RawQuery)
	proxy := map[string]any{
		"type":   "hysteria",
		"name":   nodeNameOrHost(firstNonEmpty(fragment, query.Get("remarks")), parsed.Hostname(), port),
		"server": parsed.Hostname(),
		"port":   port,
	}
	if sni := firstNonEmpty(query.Get("peer"), query.Get("sni")); sni != "" {
		proxy["sni"] = sni
	}
	if obfs := query.Get("obfs"); obfs != "" {
		proxy["obfs"] = obfs
	}
	if alpn := splitCSV(query.Get("alpn")); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	if auth := query.Get("auth"); auth != "" {
		proxy["auth-str"] = auth
	}
	if protocol := query.Get("protocol"); protocol != "" {
		proxy["protocol"] = protocol
	}
	if up := firstNonEmpty(query.Get("up"), query.Get("upmbps")); up != "" {
		proxy["up"] = up
	}
	if down := firstNonEmpty(query.Get("down"), query.Get("downmbps")); down != "" {
		proxy["down"] = down
	}
	if parseTruthyBool(query.Get("insecure")) || parseTruthyBool(query.Get("allowInsecure")) {
		proxy["skip-cert-verify"] = true
	}
	return proxy, nil
}

func parseHysteria2URI(core, fragment string) (map[string]any, error) {
	normalized, ports := splitPortHopping(core)
	parsed, err := parseLenientShareURL(normalized)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid hysteria2 share link")
	}
	port, err := parsePort(parsed.Port(), 443)
	if err != nil {
		return nil, fmt.Errorf("invalid share-link port")
	}
	query := parseQueryLenient(parsed.RawQuery)
	password := userinfoCredential(parsed.User)
	if password == "" {
		password = query.Get("auth")
	}
	if password == "" {
		return nil, fmt.Errorf("missing hysteria2 credential")
	}

	proxy := map[string]any{
		"type":     "hysteria2",
		"name":     nodeNameOrHost(firstNonEmpty(fragment, query.Get("remarks")), parsed.Hostname(), port),
		"server":   parsed.Hostname(),
		"port":     port,
		"password": password,
	}
	if mport := firstNonEmpty(ports, query.Get("mport")); mport != "" {
		proxy["ports"] = mport
	}
	if sni := firstNonEmpty(query.Get("sni"), query.Get("peer")); sni != "" {
		proxy["sni"] = sni
	}
	if parseTruthyBool(query.Get("insecure")) || parseTruthyBool(query.Get("allowInsecure")) {
		proxy["skip-cert-verify"] = true
	}
	if obfs := query.Get("obfs"); obfs != "" && obfs != "none" {
		proxy["obfs"] = obfs
		if obfsPass := query.Get("obfs-password"); obfsPass != "" {
			proxy["obfs-password"] = obfsPass
		}
	}
	if alpn := splitCSV(query.Get("alpn")); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	if pin := query.Get("pinSHA256"); pin != "" {
		proxy["fingerprint"] = pin
	}
	if up := query.Get("up"); up != "" {
		proxy["up"] = up
	}
	if down := query.Get("down"); down != "" {
		proxy["down"] = down
	}
	return proxy, nil
}

func parseTUICURI(core, fragment string) (map[string]any, error) {
	parsed, err := parseLenientShareURL(core)
	if err != nil || parsed.User == nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid tuic share link")
	}
	port, err := parsePort(parsed.Port(), 443)
	if err != nil {
		return nil, fmt.Errorf("invalid share-link port")
	}
	query := parseQueryLenient(parsed.RawQuery)
	proxy := map[string]any{
		"type":   "tuic",
		"name":   nodeNameOrHost(firstNonEmpty(fragment, query.Get("remarks")), parsed.Hostname(), port),
		"server": parsed.Hostname(),
		"port":   port,
		"udp":    true,
	}
	if password, isV5 := parsed.User.Password(); isV5 {
		proxy["uuid"] = parsed.User.Username()
		proxy["password"] = password
	} else if token := parsed.User.Username(); token != "" {
		proxy["token"] = token
	} else {
		return nil, fmt.Errorf("missing tuic credential")
	}
	if cc := query.Get("congestion_control"); cc != "" {
		proxy["congestion-controller"] = cc
	}
	if alpn := splitCSV(query.Get("alpn")); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	if sni := firstNonEmpty(query.Get("sni"), query.Get("peer")); sni != "" {
		proxy["sni"] = sni
	}
	if parseTruthyBool(query.Get("disable_sni")) {
		proxy["disable-sni"] = true
	}
	if mode := query.Get("udp_relay_mode"); mode != "" {
		proxy["udp-relay-mode"] = mode
	}
	if parseTruthyBool(query.Get("allow_insecure")) || parseTruthyBool(query.Get("insecure")) {
		proxy["skip-cert-verify"] = true
	}
	return proxy, nil
}

func parseAnyTLSURI(core, fragment string) (map[string]any, error) {
	parsed, err := parseLenientShareURL(core)
	if err != nil || parsed.User == nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid anytls share link")
	}
	password := userinfoCredential(parsed.User)
	if password == "" {
		return nil, fmt.Errorf("missing anytls credential")
	}
	port, err := parsePort(parsed.Port(), 443)
	if err != nil {
		return nil, fmt.Errorf("invalid share-link port")
	}
	query := parseQueryLenient(parsed.RawQuery)
	proxy := map[string]any{
		"type":     "anytls",
		"name":     nodeNameOrHost(firstNonEmpty(fragment, query.Get("remarks")), parsed.Hostname(), port),
		"server":   parsed.Hostname(),
		"port":     port,
		"password": password,
		"udp":      true,
	}
	if sni := firstNonEmpty(query.Get("sni"), query.Get("peer")); sni != "" {
		proxy["sni"] = sni
	}
	if parseTruthyBool(query.Get("insecure")) || parseTruthyBool(query.Get("allowInsecure")) {
		proxy["skip-cert-verify"] = true
	}
	if fp := query.Get("fp"); fp != "" {
		proxy["client-fingerprint"] = fp
	}
	if hpkp := query.Get("hpkp"); hpkp != "" {
		proxy["fingerprint"] = hpkp
	}
	if alpn := splitCSV(query.Get("alpn")); len(alpn) > 0 {
		proxy["alpn"] = alpn
	}
	return proxy, nil
}

func parseWireGuardURI(core, fragment string) (map[string]any, error) {
	parsed, err := parseLenientShareURL(core)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid wireguard share link")
	}
	port, err := parsePort(parsed.Port(), 51820)
	if err != nil {
		return nil, fmt.Errorf("invalid share-link port")
	}
	query := parseQueryLenient(parsed.RawQuery)
	privateKey := normalizeStdBase64(firstNonEmpty(userinfoCredential(parsed.User), query.Get("privatekey"), query.Get("private-key"), query.Get("privateKey")))
	publicKey := normalizeStdBase64(firstNonEmpty(query.Get("publickey"), query.Get("public-key"), query.Get("publicKey")))
	if privateKey == "" || publicKey == "" {
		return nil, fmt.Errorf("missing wireguard keys")
	}

	proxy := map[string]any{
		"type":        "wireguard",
		"name":        nodeNameOrHost(firstNonEmpty(fragment, query.Get("remarks")), parsed.Hostname(), port),
		"server":      parsed.Hostname(),
		"port":        port,
		"private-key": privateKey,
		"public-key":  publicKey,
		"udp":         true,
	}
	if psk := normalizeStdBase64(firstNonEmpty(query.Get("presharedkey"), query.Get("pre-shared-key"), query.Get("presharedKey"))); psk != "" {
		proxy["pre-shared-key"] = psk
	}

	for _, addr := range splitCSV(firstNonEmpty(query.Get("address"), query.Get("ip"))) {
		ipStr := addr
		if prefix, err := netip.ParsePrefix(addr); err == nil {
			ipStr = prefix.Addr().String()
		}
		if parsedAddr, err := netip.ParseAddr(ipStr); err == nil {
			if parsedAddr.Is4() {
				if _, ok := proxy["ip"]; !ok {
					proxy["ip"] = addr
				}
			} else if parsedAddr.Is6() {
				if _, ok := proxy["ipv6"]; !ok {
					proxy["ipv6"] = addr
				}
			}
		}
	}
	if ipv6 := query.Get("ipv6"); ipv6 != "" {
		proxy["ipv6"] = ipv6
	}
	if mtu := anyToInt(query.Get("mtu"), 0); mtu > 0 {
		proxy["mtu"] = mtu
	}
	if reserved := parseWireGuardReserved(query.Get("reserved")); len(reserved) == 3 {
		proxy["reserved"] = reserved
	}
	return proxy, nil
}

func parseWireGuardReserved(raw string) []uint8 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := splitCSV(raw)
	if len(parts) == 3 {
		out := make([]uint8, 0, 3)
		for _, p := range parts {
			v, err := strconv.Atoi(p)
			if err != nil || v < 0 || v > 255 {
				return nil
			}
			out = append(out, uint8(v))
		}
		return out
	}
	if decoded, err := decodeBase64Any(raw); err == nil && len(decoded) == 3 {
		return []uint8{decoded[0], decoded[1], decoded[2]}
	}
	return nil
}

func parseBasicProxyURI(core, fragment, scheme string) (map[string]any, error) {
	parsed, err := parseLenientShareURL(core)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid %s share link", scheme)
	}
	// Require an explicit port (and no non-root path for HTTP/HTTPS) so stray
	// website links in subscription text are never misread as proxy nodes.
	if parsed.Port() == "" {
		return nil, fmt.Errorf("missing share-link port")
	}
	if (scheme == "http" || scheme == "https") && parsed.Path != "" && parsed.Path != "/" {
		return nil, fmt.Errorf("invalid %s proxy link", scheme)
	}
	port, err := parsePort(parsed.Port(), 0)
	if err != nil {
		return nil, fmt.Errorf("invalid share-link port")
	}
	proxyType := "socks5"
	if scheme == "http" || scheme == "https" {
		proxyType = "http"
	}
	proxy := map[string]any{
		"type":   proxyType,
		"name":   nodeNameOrHost(fragment, parsed.Hostname(), port),
		"server": parsed.Hostname(),
		"port":   port,
	}
	if parsed.User != nil {
		if pass, hasPass := parsed.User.Password(); hasPass {
			proxy["username"] = parsed.User.Username()
			proxy["password"] = pass
		} else if rawUser := parsed.User.Username(); rawUser != "" {
			if decoded, decErr := decodeBase64Any(rawUser); decErr == nil {
				if u, p, ok := strings.Cut(string(decoded), ":"); ok {
					proxy["username"] = u
					proxy["password"] = p
				} else {
					proxy["username"] = rawUser
				}
			} else {
				proxy["username"] = rawUser
			}
		}
	}
	if scheme == "https" {
		proxy["tls"] = true
	}
	return proxy, nil
}

func applyWSOpts(opts map[string]any, rawPath, host, edParam, ehParam string, httpUpgrade bool) {
	path := rawPath
	if path != "" {
		if pathURL, err := url.Parse(path); err == nil && pathURL.RawQuery != "" {
			q := parseQueryLenient(pathURL.RawQuery)
			if ed := q.Get("ed"); ed != "" {
				if edParam == "" {
					edParam = ed
				}
				q.Del("ed")
				pathURL.RawQuery = q.Encode()
				path = pathURL.String()
			}
			if eh := q.Get("eh"); eh != "" && ehParam == "" {
				ehParam = eh
			}
		}
		opts["path"] = path
	}
	if host != "" {
		opts["headers"] = map[string]any{"Host": host}
	}
	if httpUpgrade {
		opts["v2ray-http-upgrade"] = true
	}
	if edParam != "" {
		if med, err := strconv.Atoi(edParam); err == nil && med > 0 {
			if httpUpgrade {
				opts["v2ray-http-upgrade-fast-open"] = true
			} else {
				opts["max-early-data"] = med
				opts["early-data-header-name"] = "Sec-WebSocket-Protocol"
			}
		}
	}
	if ehParam != "" {
		opts["early-data-header-name"] = ehParam
	}
}

func extractObfsParamHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(raw), &obj) == nil {
			if host := firstNonEmpty(stringField(obj["Host"]), stringField(obj["host"])); host != "" {
				return host
			}
		}
	}
	return raw
}

func applyXHTTPExtra(extra map[string]any, opts map[string]any) {
	if headers, ok := extra["headers"].(map[string]any); ok && len(headers) > 0 {
		opts["headers"] = headers
	}
	if v, ok := extra["noGRPCHeader"].(bool); ok && v {
		opts["no-grpc-header"] = true
	}
	if v, ok := extra["xPaddingBytes"].(string); ok && v != "" {
		opts["x-padding-bytes"] = v
	}
	if v, ok := extra["xPaddingObfsMode"].(bool); ok {
		opts["x-padding-obfs-mode"] = v
	}
	if v, ok := extra["xPaddingKey"].(string); ok && v != "" {
		opts["x-padding-key"] = v
	}
	if v, ok := extra["xPaddingHeader"].(string); ok && v != "" {
		opts["x-padding-header"] = v
	}
	if v, ok := extra["xPaddingPlacement"].(string); ok && v != "" {
		opts["x-padding-placement"] = v
	}
	if v, ok := extra["xPaddingMethod"].(string); ok && v != "" {
		opts["x-padding-method"] = v
	}
	if v, ok := extra["uplinkHTTPMethod"].(string); ok && v != "" {
		opts["uplink-http-method"] = v
	}
}

// splitShareLinkFragment strips the #fragment before URL parsing and decodes it
// leniently so unescaped '%', spaces, pipes, or brackets in airport node names
// (e.g. "#HK 100% | 1.5x") never break net/url.Parse.
func splitShareLinkFragment(raw string) (string, string) {
	idx := strings.IndexByte(raw, '#')
	if idx < 0 {
		return raw, ""
	}
	return raw[:idx], lenientUnescape(raw[idx+1:])
}

// parseLenientShareURL parses a fragment-free share-link URI, tolerating
// unescaped '@' or '%' in userinfo (common in airport-generated trojan/hy2
// links) and unescaped characters in query strings.
func parseLenientShareURL(raw string) (*url.URL, error) {
	scheme, rest, found := strings.Cut(raw, "://")
	if !found {
		return nil, fmt.Errorf("invalid share link")
	}
	auth := rest
	tail := ""
	if idx := strings.IndexAny(rest, "/?"); idx >= 0 {
		auth, tail = rest[:idx], rest[idx:]
	}
	if at := strings.LastIndex(auth, "@"); at >= 0 {
		rawUser, hostPort := auth[:at], auth[at+1:]
		if hostPort == "" {
			return nil, fmt.Errorf("missing host")
		}
		pathPart, queryPart, _ := strings.Cut(tail, "?")
		var user *url.Userinfo
		if u, p, hasColon := strings.Cut(rawUser, ":"); hasColon {
			user = url.UserPassword(lenientUnescape(u), lenientUnescape(p))
		} else {
			user = url.User(lenientUnescape(rawUser))
		}
		return &url.URL{
			Scheme:   strings.ToLower(scheme),
			User:     user,
			Host:     hostPort,
			Path:     pathPart,
			RawQuery: queryPart,
		}, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid share link")
	}
	return parsed, nil
}

// lenientUnescape percent-decodes valid %XX sequences while preserving stray
// literal '%' characters verbatim (e.g. "100%解锁"). Never turns '+' into space.
func lenientUnescape(raw string) string {
	if !strings.Contains(raw, "%") {
		return raw
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '%' && i+2 < len(raw) {
			hi, okHi := fromHex(raw[i+1])
			lo, okLo := fromHex(raw[i+2])
			if okHi && okLo {
				out = append(out, hi<<4|lo)
				i += 2
				continue
			}
		}
		out = append(out, raw[i])
	}
	return string(out)
}

func fromHex(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

// splitPortHopping normalizes hysteria2 port-hopping authorities such as
// "hy2://pass@host:443,5000-6000/?sni=x" into a standard URL using the first
// port and returns the full hop-range string separately.
func splitPortHopping(rawURL string) (string, string) {
	schemeEnd := strings.Index(rawURL, "://")
	if schemeEnd < 0 {
		return rawURL, ""
	}
	head, rest := rawURL[:schemeEnd+3], rawURL[schemeEnd+3:]
	auth, tail := rest, ""
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		auth, tail = rest[:idx], rest[idx:]
	}
	userinfo := ""
	if at := strings.LastIndex(auth, "@"); at >= 0 {
		userinfo, auth = auth[:at+1], auth[at+1:]
	}
	// Find the host:port separator outside IPv6 brackets.
	colon := strings.LastIndex(auth, ":")
	if colon < 0 {
		return rawURL, ""
	}
	if bracket := strings.LastIndex(auth, "]"); bracket >= 0 && colon < bracket {
		return rawURL, ""
	}
	host, ports := auth[:colon], auth[colon+1:]
	if !strings.ContainsAny(ports, ",-") {
		return rawURL, ""
	}
	first := ports
	if k := strings.IndexAny(ports, ",-"); k >= 0 {
		first = ports[:k]
	}
	if first == "" {
		return rawURL, ""
	}
	return head + userinfo + host + ":" + first + tail, ports
}

func userinfoCredential(user *url.Userinfo) string {
	if user == nil {
		return ""
	}
	if pass, hasPass := user.Password(); hasPass {
		return user.Username() + ":" + pass
	}
	return user.Username()
}

func nodeNameOrHost(fragment, host string, port int) string {
	if trimmed := strings.TrimSpace(fragment); trimmed != "" {
		return trimmed
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// parseQueryLenient parses URL query strings without choking on unescaped
// semicolons (common in SIP002 Shadowsocks plugin options) or stray '%'.
func parseQueryLenient(raw string) url.Values {
	if q, err := url.ParseQuery(raw); err == nil {
		return q
	}
	out := url.Values{}
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		out.Add(lenientQueryUnescape(k), lenientQueryUnescape(v))
	}
	return out
}

func lenientQueryUnescape(raw string) string {
	if decoded, err := url.QueryUnescape(raw); err == nil {
		return decoded
	}
	return lenientUnescape(strings.ReplaceAll(raw, "+", " "))
}

// decodeBase64Any decodes standard, URL-safe, unpadded, over-padded, mixed, or
// whitespace-wrapped Base64 strings.
func decodeBase64Any(raw string) ([]byte, error) {
	joined := strings.Join(strings.Fields(raw), "")
	if joined == "" {
		return nil, fmt.Errorf("empty base64 input")
	}
	normalized := strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(joined, "="))
	if normalized == "" {
		return nil, fmt.Errorf("empty base64 input")
	}
	decoded, err := base64.RawStdEncoding.DecodeString(normalized)
	if err != nil {
		return nil, fmt.Errorf("invalid base64")
	}
	return decoded, nil
}

func normalizeStdBase64(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Query decoding can turn '+' inside base64 WireGuard keys into spaces.
	fixed := strings.ReplaceAll(raw, " ", "+")
	if decoded, err := decodeBase64Any(fixed); err == nil {
		return base64.StdEncoding.EncodeToString(decoded)
	}
	return fixed
}

func decodeBase64String(raw string) string {
	if raw == "" {
		return ""
	}
	if decoded, err := decodeBase64Any(raw); err == nil {
		return string(decoded)
	}
	return raw
}

func parsePort(raw string, fallback int) (int, error) {
	if raw == "" {
		if fallback > 0 {
			return fallback, nil
		}
		return 0, fmt.Errorf("missing port")
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid port")
	}
	return port, nil
}

func anyToPort(v any) (int, error) {
	port := anyToInt(v, 0)
	if port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid port")
	}
	return port, nil
}

func anyToInt(v any, fallback int) int {
	switch val := v.(type) {
	case int:
		return val
	case int64:
		return int(val)
	case float64:
		return int(val)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
			return n
		}
	}
	return fallback
}

func stringField(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case bool:
		return strconv.FormatBool(val)
	case float64:
		return strconv.FormatInt(int64(val), 10)
	}
	return ""
}

func parseTruthyBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func splitCSV(raw string) []string {
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
