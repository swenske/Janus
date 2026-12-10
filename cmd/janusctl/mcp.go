package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// runMCP is janusctl mcp: an MCP client's stdio (Claude Desktop, any
// client that starts a command) bridged to the Controller's /api/mcp -
// the context's address and its pinned certificate, JANUS_TOKEN an API
// token made for MCP clients. Each JSON-RPC message, a line on stdin,
// is POSTed; each answer written back as a line on stdout. Written by
// hand: the reproducible .deb carries no MCP library.
// docs/guide/ai-assistant.md "MCP clients".
func runMCP(ctxFlag string, args []string) {
	name, err := mcpContext(ctxFlag, args)
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	_, ctx := currentContext(cfg, name)
	if ctx == nil || ctx.Controller == "" {
		log.Fatal("mcp: no Controller context - janusctl login -controller HOST first (-context NAME)")
	}
	token := strings.TrimSpace(os.Getenv(tokenEnv))
	if token == "" {
		log.Fatal("mcp: JANUS_TOKEN must hold an API token made for MCP clients (the Controller's API tokens page, \"For MCP clients\")")
	}
	tlsConfig, err := ctx.controllerTLS()
	if err != nil {
		log.Fatal(err)
	}
	url := "https://" + ctx.Controller + "/api/mcp"
	client := &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{TLSClientConfig: tlsConfig, Proxy: http.ProxyFromEnvironment}}
	fmt.Fprintf(os.Stderr, "janusctl mcp: %s\n", url)
	b := &mcpBridge{url: url, token: token, client: client, out: os.Stdout}
	if err := b.run(os.Stdin); err != nil {
		log.Fatal(err)
	}
}

// mcpContext is the context janusctl mcp uses: its own -context, as an
// MCP client's configuration gives it (`"args": ["mcp", "-context",
// "prod"]`), else the global one before the command, else the current
// one.
func mcpContext(global string, args []string) (string, error) {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	name := fs.String("context", "", "the Controller's context (default: the current one)")
	parseAnywhere(fs, args)
	if fs.NArg() > 0 {
		return "", fmt.Errorf("mcp takes no argument (got %q)", fs.Args())
	}
	if *name != "" {
		return *name, nil
	}
	return global, nil
}

// mcpBridge relays JSON-RPC messages between a line-delimited stream and
// an MCP Streamable HTTP endpoint.
type mcpBridge struct {
	url, token string
	client     *http.Client
	out        io.Writer

	wmu     sync.Mutex
	vmu     sync.Mutex
	version string // the protocol version initialize agreed on
}

// run relays every line of in, several at once (a long tool call
// doesn't hold the next), until in ends and every answer is written.
func (b *mcpBridge) run(in io.Reader) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		msg := append([]byte(nil), line...)
		var head struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(msg, &head)
		if head.Method == "initialize" {
			// Answered before anything else is sent: it sets the version.
			b.relay(msg, head.ID, true)
			continue
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			b.relay(msg, head.ID, false)
		}()
	}
	wg.Wait()
	return sc.Err()
}

// relay POSTs one message and writes its answers; a failure becomes the
// request's JSON-RPC error (a notification's is only logged).
func (b *mcpBridge) relay(msg, id json.RawMessage, initialize bool) {
	err := b.post(msg, initialize)
	if err == nil {
		return
	}
	if len(id) == 0 || string(id) == "null" {
		fmt.Fprintf(os.Stderr, "janusctl mcp: %v\n", err)
		return
	}
	e, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": err.Error()}})
	b.write(e)
}

func (b *mcpBridge) post(msg []byte, initialize bool) error {
	req, err := http.NewRequest("POST", b.url, bytes.NewReader(msg))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	b.vmu.Lock()
	if b.version != "" {
		req.Header.Set("MCP-Protocol-Version", b.version)
	}
	b.vmu.Unlock()
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		text := strings.TrimSpace(string(data))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			text = e.Error
		}
		return fmt.Errorf("the Controller answered %s: %s", resp.Status, text)
	}
	if resp.StatusCode == http.StatusAccepted {
		return nil // a notification or a response: nothing comes back
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return b.events(resp.Body, initialize)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	return b.answer(data, initialize)
}

// events writes each event's data of a server-sent stream.
func (b *mcpBridge) events(body io.Reader, initialize bool) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	var data []string
	flush := func() error {
		if len(data) == 0 {
			return nil
		}
		d := strings.Join(data, "\n")
		data = nil
		return b.answer([]byte(d), initialize)
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if err := flush(); err != nil {
				return err
			}
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := flush(); err != nil {
		return err
	}
	return sc.Err()
}

// answer writes one JSON-RPC message as a line - initialize's also
// gives the version the next requests carry.
func (b *mcpBridge) answer(data []byte, initialize bool) error {
	var line bytes.Buffer
	if err := json.Compact(&line, data); err != nil {
		return errors.New("the Controller's answer isn't JSON")
	}
	if initialize {
		var r struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		if json.Unmarshal(data, &r) == nil && r.Result.ProtocolVersion != "" {
			b.vmu.Lock()
			b.version = r.Result.ProtocolVersion
			b.vmu.Unlock()
		}
	}
	b.write(line.Bytes())
	return nil
}

func (b *mcpBridge) write(line []byte) {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	_, _ = b.out.Write(append(line, '\n'))
}
