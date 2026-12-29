package client

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/slackhq/nebula/cert"
	"github.com/trustos/hopssh/internal/portmap"
)

// RunStatus is the exported CLI entry for `hop-agent status`. Phase NN
// extracted status.go from cmd/agent into internal/client because the
// implementation depends on internal types (configDir, Enrollment,
// readServiceStatus, loadPrimaryEnrollment).
func RunStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	network := fs.String("network", "", "Show status for one enrollment (default: all)")
	cfgDir := fs.String("config-dir", "", "Override config directory")
	fs.Parse(args)

	if *cfgDir != "" {
		configDir = resolveConfigDir(*cfgDir)
	}

	reg := loadPrimaryEnrollment()

	if reg.Len() == 0 {
		fmt.Printf("Status:     not enrolled\n")
		fmt.Printf("Config:     %s\n", configDir)
		fmt.Println("\nRun 'hop-agent enroll --endpoint <url>' to join a network.")
		return
	}

	serviceStatus := readServiceStatus()

	filter := strings.TrimSpace(*network)
	var targets []*Enrollment
	if filter != "" {
		e := reg.Get(filter)
		if e == nil {
			fmt.Fprintf(os.Stderr, "No enrollment named %q (available: %v)\n", filter, reg.Names())
			os.Exit(1)
		}
		targets = []*Enrollment{e}
	} else {
		targets = reg.List()
	}

	fmt.Printf("Service:    %s\n", serviceStatus)
	fmt.Printf("Config:     %s\n", configDir)
	fmt.Printf("Enrollments (%d):\n", len(targets))
	outside := outsidePorts(configDir)
	for i, e := range targets {
		if i > 0 {
			fmt.Println()
		}
		printEnrollmentStatus(e, outside[e.Name])
	}
}

func printEnrollmentStatus(e *Enrollment, outside *OutsidePortStatus) {
	dir := enrollmentDir(configDir, e.Name)
	fmt.Printf("  • %s\n", e.Name)
	fmt.Printf("      Endpoint:   %s\n", e.Endpoint)
	fmt.Printf("      Node ID:    %s\n", e.NodeID)
	if e.DNSDomain != "" {
		fmt.Printf("      DNS:        .%s\n", e.DNSDomain)
	}

	certPath := filepath.Join(dir, "node.crt")
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		fmt.Printf("      Cert:       missing (%s)\n", certPath)
		return
	}
	c, _, err := cert.UnmarshalCertificateFromPEM(certPEM)
	if err != nil {
		fmt.Printf("      Cert:       invalid (%v)\n", err)
		return
	}

	nebulaIP := "unknown"
	networks := c.Networks()
	if len(networks) > 0 {
		nebulaIP = networks[0].String()
	}
	remaining := time.Until(c.NotAfter())
	certStatus := "valid"
	switch {
	case remaining <= 0:
		certStatus = "EXPIRED"
	case remaining < 2*time.Hour:
		certStatus = fmt.Sprintf("valid (expires in %s — renewal imminent)", remaining.Truncate(time.Minute))
	default:
		certStatus = fmt.Sprintf("valid (expires in %s)", remaining.Truncate(time.Minute))
	}
	groups := c.Groups()

	fmt.Printf("      Nebula IP:  %s\n", nebulaIP)
	if outside != nil {
		fmt.Printf("      Outside:    %s\n", outsideText(*outside))
	}
	fmt.Printf("      Cert:       %s\n", certStatus)
	if len(groups) > 0 {
		fmt.Printf("      Groups:     %s\n", strings.Join(groups, ", "))
	}
	if e.TunMode != "" {
		fmt.Printf("      TUN mode:   %s\n", e.TunMode)
	}
}

// outsidePorts asks the agent that runs from dir for the outside port of each
// network. Only the running agent knows it. Without one, with one that is too
// old to say it, or without the right to ask, there is nothing to show.
func outsidePorts(dir string) map[string]*OutsidePortStatus {
	addr, token, err := localAPIAccess(dir)
	if err != nil {
		return nil
	}
	req, err := http.NewRequest("GET", "http://"+addr+"/local/status", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var st struct {
		Enrollments []struct {
			Name        string             `json:"name"`
			OutsidePort *OutsidePortStatus `json:"outsidePort"`
		} `json:"enrollments"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st) != nil {
		return nil
	}
	out := map[string]*OutsidePortStatus{}
	for _, e := range st.Enrollments {
		out[e.Name] = e.OutsidePort
	}
	return out
}

func outsideText(o OutsidePortStatus) string {
	// A zone could be any text; an outside address has none.
	if addr, err := netip.ParseAddrPort(o.Address); err == nil && addr.Addr().Zone() == "" {
		return addr.String() + " (port opened by the router)"
	}
	if reason := portmap.CleanText(o.Reason); reason != "" {
		return "no port (" + reason + ")"
	}
	return "asking the router for a port"
}

// readServiceStatus moved to service_status.go in Phase NN — both
// CLI status and local_api.go's status snapshot use it.
