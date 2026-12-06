package config

import (
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"strconv"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/voc/srtrelay/auth"
	"github.com/voc/srtrelay/timesync"
)

const MetricsNamespace = "srtrelay"

type Config struct {
	App     AppConfig     `toml:"app"`
	Auth    AuthConfig    `toml:"auth"`
	API     APIConfig     `toml:"api"`
	Profile ProfileConfig `toml:"profile"`

	MISBSync MISBSyncConfig `toml:"misbSync"`
}

type AppConfig struct {
	// Deprecated, use Addresses
	DeprecatedAddress string `toml:"address"`

	// List of addresses to bind to
	Addresses []string `toml:"addresses"`

	// Address to use for API responses
	PublicAddress string `toml:"publicAddress"`

	// SRT LatencyMs in milliseconds
	LatencyMs uint `toml:"latency"`

	// total buffer size in bytes, determines maximum delay of a client
	Buffersize uint `toml:"buffersize"`

	// Whether to sync clients to GOP start
	SyncClients bool `toml:"syncClients"`

	// The value up to which the Reorder Tolerance may grow, 0 by default
	LossMaxTTL uint32 `toml:"lossMaxTTL"`

	// max size of packets in bytes, default is 1316
	PacketSize uint32 `toml:"packetSize"`
}

type AuthConfig struct {
	Type   string                `toml:"type"`
	Static auth.StaticAuthConfig `toml:"static"`
	HTTP   auth.HTTPAuthConfig   `toml:"http"`
}

type APIConfig struct {
	Enabled bool   `toml:"enabled"`
	Address string `toml:"address"`
	Port    uint   `toml:"port"`
}

type ProfileConfig struct {
	Address string `toml:"address"`
}

// MISBSyncConfig tunes the alignment of streams by their MISB ST 0604 time stamps
type MISBSyncConfig struct {
	// Align published streams by their MISB ST 0604 time stamps: each packet is held until
	// targetLatency after the capture time its stream's clock maps it to, so that all aligned
	// streams present pictures captured at the same time together. Streams without time stamps
	// pass straight through. Off by default, since aligned streams are presented targetLatency
	// after capture. When it's on, the host running the relay should have a disciplined clock, so
	// that targetLatency is kept accurately.
	DoMISBSync bool `toml:"doMisbSync"`

	// The latency of every aligned stream, from capture by its MISB ST 0604 time stamps to
	// presentation by the relay's clock. Streams that reach the relay later than this, or whose
	// time stamps are ahead of the relay's clock, are dropped.
	TargetLatency auth.Duration `toml:"targetLatency"`

	// With doMisbSync on, warn at startup if no time client disciplines the relay's clock, which
	// targetLatency is measured against
	WarnOnUndisciplinedClock bool `toml:"warnOnUndisciplinedClock"`
}

// GetAuthenticator creates a new authenticator according to AuthConfig
func GetAuthenticator(conf AuthConfig) (auth.Authenticator, error) {
	switch conf.Type {
	case "static":
		return auth.NewStaticAuth(conf.Static), nil
	case "http":
		return auth.NewHTTPAuth(conf.HTTP), nil
	default:
		return nil, fmt.Errorf("unknown auth type '%v'", conf.Type)
	}
}

// Parse tries to find and parse config from paths in order
func Parse(paths []string) (*Config, error) {
	// set defaults
	config := Config{
		App: AppConfig{
			Addresses:  []string{"localhost:1337"},
			LatencyMs:  200,
			Buffersize: 384000, // 1s @ 3Mbits/s
			PacketSize: 1316,   // max is 1456
		},
		Auth: AuthConfig{
			Type: "static",
			Static: auth.StaticAuthConfig{
				// Allow everything by default
				Allow: []string{"*"},
			},
			HTTP: auth.HTTPAuthConfig{
				URL:           "http://localhost:8080/publish",
				Timeout:       auth.Duration(time.Second),
				Application:   "stream",
				PasswordParam: "auth",
			},
		},
		API: APIConfig{
			Enabled: true,
			Address: ":8080",
		},
		MISBSync: MISBSyncConfig{
			TargetLatency:            auth.Duration(timesync.DefaultTargetLatency),
			WarnOnUndisciplinedClock: true,
		},
	}

	var data []byte
	var err error

	// try to read file from given paths
	for _, path := range paths {
		data, err = os.ReadFile(path)
		if err == nil {
			log.Println("Read config from", path)
			break
		} else {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
	}

	// parse toml
	if data != nil {
		err = toml.Unmarshal(data, &config)
		if err != nil {
			return nil, err
		}
	} else {
		log.Println("Config file not found, using defaults")
	}

	// support old config files
	if config.App.DeprecatedAddress != "" {
		log.Println("Note: config option address is deprecated, please use addresses")
		config.App.Addresses = []string{config.App.DeprecatedAddress}
	}

	return &config, nil
}

var (
	ipv4Loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	ipv6Loopback = netip.IPv6Loopback()
)

func ParseAddress(addr string) ([]netip.AddrPort, error) {
	// parse address
	addrStr, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		if _, ok := err.(*net.AddrError); ok {
			return nil, fmt.Errorf("invalid address: %q", addr)
		}
		return nil, err
	}

	// parse port
	portInt, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("invalid port: %q", portStr)
	}

	if addrStr == "localhost" {
		return []netip.AddrPort{
			netip.AddrPortFrom(ipv4Loopback, uint16(portInt)),
			netip.AddrPortFrom(ipv6Loopback, uint16(portInt)),
		}, nil
	}

	// listen on both IPv4 and IPv6 if address is empty
	// (e.g. ":1337")
	if addrStr == "" {
		return []netip.AddrPort{
			netip.AddrPortFrom(netip.IPv6Unspecified(), uint16(portInt)),
		}, nil
	}

	addrPort, err := netip.ParseAddrPort(addr)
	if err != nil {
		return nil, err
	}
	return []netip.AddrPort{addrPort}, nil
}
