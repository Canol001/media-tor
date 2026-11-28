package main

// The network side of MEDIA-TOR: the hub every device registers with, the
// agent that runs on each device, and the commands that control the agent.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"mediator/internal/auth"
	"mediator/internal/mesh/agent"
	"mediator/internal/mesh/coordinator"
	"mediator/internal/mesh/relay"
	"mediator/internal/monitor"
	"mediator/internal/prompt"
)

const (
	// The data folders keep their first names, so upgrades need move nothing.
	agentData = "/var/lib/mtnet"
	hubData   = "/var/lib/mtnet-coordinator"

	defaultSocket = "/run/mediator/agent.sock"
)

func noArguments(flags *flag.FlagSet) error {
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	return nil
}

func hubPassword(args []string) error {
	flags := flag.NewFlagSet("hub passwd", flag.ExitOnError)
	data := flags.String("data", hubData, "hub data folder")
	flags.Parse(args)
	if err := noArguments(flags); err != nil {
		return err
	}
	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	accounts := auth.New(*data)
	names, err := accounts.List()
	if err != nil {
		return err
	}
	password, err := prompt.NewPassword()
	if err != nil {
		return err
	}
	create := !slices.Contains(names, coordinator.AdminUser)
	if err := accounts.SetPassword(coordinator.AdminUser, password, create); err != nil {
		return err
	}
	fmt.Println("The hub password is set.")
	return nil
}

func runHub(args []string) error {
	flags := flag.NewFlagSet("hub", flag.ExitOnError)
	data := flags.String("data", hubData, "hub data folder")
	listen := flags.String("listen", ":8443", "address to listen on")
	subnetText := flags.String("subnet", "10.77.0.0/16", "address range for devices (first run only)")
	certFile := flags.String("tls-cert", "", "certificate for your domain (default: self-signed)")
	keyFile := flags.String("tls-key", "", "key for -tls-cert")
	withRelay := flags.Bool("relay", true, "forward traffic between devices that cannot connect directly")
	relayLimit := flags.Float64("relay-limit", 0, "most the relay may forward, in Mbit/s (0: no limit)")
	flags.Parse(args)
	if err := noArguments(flags); err != nil {
		return err
	}
	if (*certFile == "") != (*keyFile == "") {
		return errors.New("-tls-cert and -tls-key must be used together")
	}
	if !(*relayLimit >= 0 && *relayLimit <= 100_000) {
		return errors.New("-relay-limit must be between 0 and 100000")
	}
	subnet, err := netip.ParsePrefix(*subnetText)
	if err != nil {
		return err
	}

	var cert tls.Certificate
	fingerprint := ""
	if *certFile != "" {
		cert, err = tls.LoadX509KeyPair(*certFile, *keyFile)
	} else {
		cert, fingerprint, err = coordinator.SelfSigned(*data)
	}
	if err != nil {
		return err
	}
	c, err := coordinator.New(*data, subnet, fingerprint)
	if err != nil {
		return err
	}
	if *withRelay {
		c.EnableRelay(relay.NewServer(int(*relayLimit * 1_000_000 / 8)))
	}
	handler, err := c.Handler()
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	log.Printf("hub listening on %s, device range %s", listener.Addr(), c.Subnet())
	switch {
	case !*withRelay:
		log.Print("relay off")
	case *relayLimit > 0:
		log.Printf("relay on, limited to %g Mbit/s", *relayLimit)
	default:
		log.Print("relay on, no speed limit")
	}
	if fingerprint != "" {
		log.Printf("self-signed certificate, SHA-256 fingerprint %s", fingerprint)
	}
	if names, err := auth.New(*data).List(); err == nil && len(names) == 0 {
		log.Printf("set the dashboard password with: mediator hub passwd -data %q", *data)
	}
	srv := &http.Server{
		Handler:           handler,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       20 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		// Internet scanners would otherwise fill the log with TLS errors.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	return serveUntilStopped(srv, func() error { return srv.ServeTLS(listener, "", "") })
}

// serveUntilStopped runs a server until it fails or the program is asked to
// stop. Waiting requests are cut off rather than waited for.
func serveUntilStopped(srv *http.Server, start func() error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	failed := make(chan error, 1)
	go func() { failed <- start() }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
		log.Print("stopping")
		return srv.Close()
	}
}

// listenSocket opens the agent's control socket. Its owner and group may use it.
func listenSocket(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	// A socket file left by a crash must be removed; one in use must not.
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return nil, fmt.Errorf("another agent is already using %s", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func runAgent(args []string) error {
	flags := flag.NewFlagSet("agent", flag.ExitOnError)
	data := flags.String("data", agentData, "agent data folder")
	port := flags.Int("port", 41820, "UDP port for WireGuard")
	socket := flags.String("socket", defaultSocket, "control socket")
	advertise := flags.String("advertise", "", "extra IP:PORT where other devices can reach this one (comma separated)")
	verbose := flags.Bool("verbose", false, "log WireGuard messages")
	health := flags.Bool("monitor", true, "send this device's health to the hub, for devices that manage the network")
	flags.Parse(args)
	if err := noArguments(flags); err != nil {
		return err
	}
	if *port < 0 || *port > 65535 {
		return errors.New("-port must be between 0 and 65535")
	}
	var extra []netip.AddrPort
	if *advertise != "" {
		for _, text := range strings.Split(*advertise, ",") {
			e, err := netip.ParseAddrPort(strings.TrimSpace(text))
			if err != nil {
				return fmt.Errorf("-advertise: %w", err)
			}
			extra = append(extra, e)
		}
	}
	config := agent.Config{Dir: *data, Port: *port, Advertise: extra, Verbose: *verbose}
	if *health {
		config.Monitor = monitor.New()
	}
	a, err := agent.New(config)
	if err != nil {
		return err
	}
	listener, err := listenSocket(*socket)
	if err != nil {
		return err
	}
	log.Printf("control socket %s", *socket)
	a.Start()
	defer a.Close()
	srv := &http.Server{Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	return serveUntilStopped(srv, func() error { return srv.Serve(listener) })
}

// control sends one command to the agent running on this machine.
func control(command string, args []string) error {
	flags := flag.NewFlagSet(command, flag.ExitOnError)
	socket := flags.String("socket", defaultSocket, "the agent's control socket")
	var server, key, name string
	if command == "join" {
		flags.StringVar(&server, "server", "", "hub address")
		flags.StringVar(&key, "key", "", "join key")
		flags.StringVar(&name, "name", "", "name for this device")
	}
	flags.Parse(args)
	if err := noArguments(flags); err != nil {
		return err
	}

	method, body := http.MethodPost, []byte(nil)
	switch command {
	case "status":
		method = http.MethodGet
	case "join":
		if server == "" || key == "" {
			return errors.New("join needs -server and -key")
		}
		var err error
		body, err = json.Marshal(map[string]string{"server": server, "key": key, "name": name})
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequest(method, "http://agent/"+command, bytes.NewReader(body))
	if err != nil {
		return err
	}
	res, err := agent.SocketClient(*socket).Do(req)
	if err != nil {
		return fmt.Errorf("cannot talk to the agent (is it running, and are you root?): %w", err)
	}
	defer res.Body.Close()
	var out struct {
		agent.Status
		Error string `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return errors.New(out.Error)
	}
	show(out.Status, out.Error)
	return nil
}

func show(s agent.Status, problem string) {
	fmt.Println("State:  ", s.State)
	if problem != "" {
		fmt.Println("Problem:", problem)
	}
	if s.Server != "" {
		fmt.Println("Hub:    ", s.Server)
	}
	if s.Address.IsValid() {
		fmt.Printf("Address: %s (%s)\n", s.Address, s.Name)
	}
	for _, p := range s.Peers {
		link := "no connection"
		switch {
		case p.Relayed:
			link = "relayed through the hub"
		case p.Connected:
			link = "direct via " + p.Endpoint
		}
		fmt.Printf("  %-20s %-15s %s\n", p.Name, p.Address, link)
	}
}
