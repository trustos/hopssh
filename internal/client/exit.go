package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Exit nodes (docs/wiki/decisions/exit-nodes.md). A node offered as an exit
// forwards the internet traffic of the nodes that chose it. A node that chose
// one sends its internet traffic there, and nowhere while it cannot (it fails
// closed). The device side: what it knows (exit.json), what its Nebula runs
// (exit_config.go), what the system does (exit_<os>.go).

const exitFileName = "exit.json"

// exitChoice is what this device knows of exits on one network, saved in
// exit.json so that a start applies it before any heartbeat.
type exitChoice struct {
	// Offer: the network offers this node as an exit node (the dashboard).
	Offer bool `json:"offer,omitempty"`
	// Via is the node ID of the exit chosen, "" for none; SetAt is when it
	// was chosen (unix ms), 0 if it never was.
	Via   string `json:"via,omitempty"`
	SetAt int64  `json:"setAt,omitempty"`
	// What the server last said of the chosen exit: ready, offline or gone,
	// its mesh address and its name.
	State string `json:"state,omitempty"`
	VpnIP string `json:"vpnIp,omitempty"`
	Name  string `json:"name,omitempty"`
}

// The exit part of the heartbeat answer (internal/api/exit.go).
type exitAnswerMsg struct {
	Offer bool        `json:"offer"`
	Use   *exitUseMsg `json:"use"`
}

type exitUseMsg struct {
	Via   string `json:"via"`
	SetAt int64  `json:"setAt"`
	State string `json:"state"`
	VpnIP string `json:"vpnIp"`
	Name  string `json:"name"`
}

func loadExitChoice(dir string) exitChoice {
	var c exitChoice
	b, err := os.ReadFile(filepath.Join(dir, exitFileName))
	if err != nil {
		return c
	}
	if err := json.Unmarshal(b, &c); err != nil {
		log.Printf("[exit] %s: %v", filepath.Join(dir, exitFileName), err)
		return exitChoice{}
	}
	return c
}

func saveExitChoice(dir string, c exitChoice) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, exitFileName), b, 0600)
}

// adoptExit merges the server's answer a into local. reported is the SetAt
// the heartbeat carried; a choice made on the device after it left is kept,
// and resend says the next heartbeat must carry it. Otherwise the server had
// the device's choice when it answered, and its answer stands: the choice it
// kept, a later one made in the dashboard, or none when it refused it.
func adoptExit(local exitChoice, reported int64, a exitAnswerMsg) (next exitChoice, resend bool) {
	next = local
	next.Offer = a.Offer
	if local.SetAt > reported {
		return next, true
	}
	u := a.Use
	if u == nil {
		return exitChoice{Offer: a.Offer}, false
	}
	if u.Via != local.Via {
		next.VpnIP = ""
	}
	next.Via, next.SetAt, next.State, next.Name = u.Via, u.SetAt, u.State, u.Name
	if u.VpnIP != "" {
		next.VpnIP = u.VpnIP
	}
	if next.Via == "" {
		next.State, next.VpnIP, next.Name = "", "", ""
	}
	return next, false
}

// exitEnv is what a plan depends on besides the choice.
type exitEnv struct {
	GOOS    string
	Kernel  bool // the network has a system interface (kernel TUN)
	Blocked bool // the switch "Block incoming" is on
	NATTool bool // iptables (Linux), pfctl (macOS)
	// For the subnets of other nodes (planSubnets): the networks the
	// device is on, and the addresses it reaches the mesh by.
	Local []netip.Prefix
	Keep  []netip.Addr
}

// exitPlan is what this device does about exits on one network.
type exitPlan struct {
	// Serve: forward for others. Reason: why an offered node does not, in
	// the words the server knows (internal/api/exit.go).
	Serve  bool
	Reason string
	// Use: an exit is chosen and used here; the internet goes through Via,
	// or nowhere while Via is not valid (the exit is gone, its address
	// unknown).
	Use bool
	Via netip.Addr
	// Err: why a chosen exit is not used here; nothing changes then.
	Err string

	// Gateway: the subnets an admin approved for this node to forward to
	// (subnets.go); GatewayReason, in the words of Reason, why it does not.
	Gateway       []netip.Prefix
	GatewayReason string
	// Routes: the other nodes' subnets this device sends through them;
	// Skipped: those it does not, and why, for the log.
	Routes  []subnetRoute
	Skipped []string
}

func planExit(c exitChoice, e exitEnv) exitPlan {
	var p exitPlan
	supported := e.GOOS == "linux" || e.GOOS == "darwin"
	if c.Offer {
		switch {
		case e.Blocked:
			p.Reason = "incoming-blocked"
		case e.GOOS == "windows":
			p.Reason = "windows"
		case !supported:
			p.Reason = "other"
		case !e.Kernel:
			p.Reason = "userspace"
		case !e.NATTool:
			p.Reason = "no-nat-tool"
		default:
			p.Serve = true
		}
	}
	if c.Via == "" {
		return p
	}
	switch {
	case c.Offer:
		p.Err = "This device is an exit node of this network, so it can't use one."
	case !supported:
		p.Err = "This device can't send its traffic through an exit node: that works on Linux and macOS."
	case !e.Kernel:
		p.Err = "This device can't send its traffic through an exit node: the network runs inside the app here, without a system interface."
	default:
		p.Use = true
		if ip, err := netip.ParseAddr(c.VpnIP); err == nil && ip.Is4() && c.State != "gone" {
			p.Via = ip
		}
	}
	return p
}

// overlay is what the plan adds to the config Nebula runs.
func (p exitPlan) overlay(goos string) exitOverlay {
	o := exitOverlay{Serve: p.Serve, Routes: p.Routes}
	if p.GatewayReason == "" {
		o.Gateway = p.Gateway
	}
	if p.Use {
		o.Via = p.Via
		if goos == "linux" {
			o.Mark = exitMark
		}
	}
	return o
}

func (p exitPlan) useState() string {
	switch {
	case !p.Use:
		return "none"
	case p.Via.IsValid():
		return "ready"
	default:
		return "blocked"
	}
}

func exitEnvFor(dir string, kernel bool) exitEnv {
	return exitEnv{GOOS: runtime.GOOS, Kernel: kernel, Blocked: incomingBlocked(dir), NATTool: exitNATTool()}
}

// planFor is the plan of the network in dir: its exit and its subnets.
func planFor(dir string, kernel bool) exitPlan {
	e := exitEnvFor(dir, kernel)
	s := loadSubnets(dir)
	if len(s.Routes) > 0 && kernel {
		e.Local, e.Keep = localPrefixes(), subnetKeep(dir, s.ControlPlane)
	}
	p := planExit(loadExitChoice(dir), e)
	planSubnets(&p, s, e)
	return p
}

// exitOverlayFor is the overlay a start of the network in dir loads.
func exitOverlayFor(dir string, kernel bool) exitOverlay {
	return exitOverlayOfPlan(planFor(dir, kernel))
}

// exitOverlayOfPlan is the plan's overlay. On Linux, while any network of
// the device uses an exit, every network's Nebula marks its packets: the
// policy rules would send them through the exit too, or, while it is gone,
// nowhere.
func exitOverlayOfPlan(p exitPlan) exitOverlay {
	o := p.overlay(runtime.GOOS)
	if runtime.GOOS == "linux" && o.Mark == 0 && exitChosen("") {
		o.Mark = exitMark
	}
	return o
}

// exitRuntime is an instance's exit state since this process started.
type exitRuntime struct {
	mu sync.Mutex
	// What the last reconcile applied, and what failed (the report's
	// "failed", the local status's error).
	serving  bool
	serveErr string
	useErr   string
	// The same for the subnets of a gateway, and the peer routes last
	// left out (logged when they change).
	gwServing bool
	gwErr     string
	skipped   string
	// renewAt is when the last renewal the heartbeat asked for began.
	renewAt time.Time
	// What the system has: set up by exitSystemUse and exitSystemServe,
	// the DNS by setExitDNS.
	used   exitUseState
	served exitServeState
	dns    netip.Addr
}

// exitReport is the exit part of the heartbeat: whether this node forwards
// for others, and the device's own choice, so a choice made here reaches the
// server. It returns the SetAt it carries.
func exitReport(inst *meshInstance) (map[string]any, int64) {
	c := loadExitChoice(inst.dir())
	e := exitEnvFor(inst.dir(), isKernelSvc(inst.liveSvc()))
	plan := planExit(c, e)
	planSubnets(&plan, loadSubnets(inst.dir()), e) // the gateway's part
	inst.exitRt.mu.Lock()
	serving, serveErr := inst.exitRt.serving, inst.exitRt.serveErr
	gwServing, gwErr := inst.exitRt.gwServing, inst.exitRt.gwErr
	inst.exitRt.mu.Unlock()
	r := map[string]any{"serving": serving}
	switch {
	case plan.Reason != "":
		r["reason"] = plan.Reason
	case plan.Serve && !serving && serveErr != "":
		r["reason"] = "failed"
	}
	if c.SetAt > 0 {
		r["use"] = map[string]any{"via": c.Via, "setAt": c.SetAt, "state": plan.useState()}
	}
	if len(plan.Gateway) > 0 {
		s := map[string]any{"serving": gwServing}
		switch {
		case plan.GatewayReason != "":
			s["reason"] = plan.GatewayReason
		case !gwServing && gwErr != "":
			s["reason"] = "failed"
		}
		r["subnets"] = s
	}
	return r, c.SetAt
}

// applyExitAnswer takes the exit part of a heartbeat answer: it saves what
// changed and brings the network in line. renew: the server asks for a
// certificate that carries what the offer needs.
func applyExitAnswer(inst *meshInstance, a *exitAnswerMsg, reported int64, renew bool) {
	if a != nil {
		local := loadExitChoice(inst.dir())
		next, resend := adoptExit(local, reported, *a)
		if next != local {
			if err := saveExitChoice(inst.dir(), next); err != nil {
				log.Printf("[exit %s] save: %v", inst.name(), err)
			} else if next.Via != local.Via {
				inst.exitTrial.chosen(next.Via) // in the dashboard
			}
		}
		if resend {
			inst.signalHeartbeat()
		}
	}
	// A start in progress loads exit.json itself, and the next heartbeat
	// checks again.
	if inst.startMu.TryLock() {
		if err := reconcileExit(inst); err != nil && !errors.Is(err, errNotLive) {
			log.Printf("[exit %s] %v", inst.name(), err)
		}
		inst.startMu.Unlock()
		go tryExit(inst)
	}
	if renew {
		inst.exitRt.mu.Lock()
		due := time.Since(inst.exitRt.renewAt) > time.Minute
		if due {
			inst.exitRt.renewAt = time.Now()
		}
		inst.exitRt.mu.Unlock()
		if due {
			go func() {
				if err := renewCert(inst); err != nil {
					log.Printf("[exit %s] renewal for the exit node's certificate: %v", inst.name(), err)
					return
				}
				// The server counts the offer ready once it has the new
				// cert and a beat that says this node forwards: send that
				// beat now, not in a minute.
				inst.signalHeartbeat()
			}()
		}
	}
}

func isKernelSvc(svc meshService) bool {
	_, ok := svc.(*kernelTunMeshService)
	return ok
}

// reconcileExit brings the running network in line with exit.json and
// subnets.json: first the config Nebula runs (the exit's routes, the mark
// of its socket, the subnets' routes, the firewall rules of an exit and a
// gateway), then the system (forwarding, routes, DNS). On every heartbeat,
// after every start, and on a choice made on the device. Caller holds
// startMu.
func reconcileExit(inst *meshInstance) error {
	svc := inst.liveSvc()
	if svc == nil {
		return errNotLive
	}
	exitInstances.Store(inst.name(), inst)
	k, kernel := svc.(*kernelTunMeshService)
	plan := planFor(inst.dir(), kernel)
	logSkippedRoutes(inst, plan.Skipped)
	if !kernel {
		// Nothing of the system to change, and of the config only the mark
		// (exitOverlayOfPlan); its Err says why it does not use an exit.
		cfgErr := reloadExitConfig(inst, svc, exitOverlayOfPlan(plan))
		inst.exitRt.mu.Lock()
		inst.exitRt.serving, inst.exitRt.serveErr, inst.exitRt.useErr = false, "", plan.Err
		inst.exitRt.gwServing, inst.exitRt.gwErr = false, ""
		inst.exitRt.mu.Unlock()
		return cfgErr
	}

	// Linux: the policy rules go in after Nebula's socket has its mark,
	// and come out before it loses it; macOS binds the socket in
	// exitSystemUse, before its routes.
	var useErr error
	if !plan.Use {
		useErr = exitSystemUse(inst, k, plan)
	}
	cfgErr := reloadExitConfig(inst, svc, exitOverlayOfPlan(plan))
	if plan.Use {
		if cfgErr != nil && runtime.GOOS == "linux" {
			// Without the mark the rules would take Nebula's own packets.
			useErr = fmt.Errorf("the network's config: %w", cfgErr)
		} else {
			useErr = exitSystemUse(inst, k, plan)
		}
	}
	var gateway []netip.Prefix
	if plan.GatewayReason == "" && cfgErr == nil {
		gateway = plan.Gateway
	}
	fwdErr, dnsErr := exitSystemServe(inst, k, plan.Serve && cfgErr == nil, gateway)

	inst.exitRt.mu.Lock()
	inst.exitRt.serving = plan.Serve && cfgErr == nil && fwdErr == nil && dnsErr == nil
	inst.exitRt.serveErr = errString(errors.Join(fwdErr, dnsErr))
	if plan.Serve && cfgErr != nil {
		inst.exitRt.serveErr = cfgErr.Error()
	}
	inst.exitRt.gwServing = len(gateway) > 0 && fwdErr == nil
	inst.exitRt.gwErr = errString(fwdErr)
	if cfgErr != nil {
		inst.exitRt.gwErr = cfgErr.Error()
	}
	inst.exitRt.useErr = plan.Err
	if useErr != nil {
		inst.exitRt.useErr = useErr.Error()
	}
	inst.exitRt.mu.Unlock()
	return errors.Join(cfgErr, useErr, fwdErr, dnsErr)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// reloadExitConfig gives the running Nebula the overlay o, by an in-place
// reload, when it runs another. Only the overlay's parts of the text change.
func reloadExitConfig(inst *meshInstance, svc meshService, o exitOverlay) error {
	ip, ok := svc.(inPlaceConfig)
	ctrl := svc.NebulaControl()
	if !ok || ip.loaded() == nil || ctrl == nil {
		return errors.New("this network can't change its config while it runs")
	}
	conf := ip.loaded()
	path := filepath.Join(inst.dir(), "nebula.yaml")
	unlock := lockNebulaYAML(path)
	defer unlock()

	base := conf.loadedText()
	running, err := parseNebulaYAML([]byte(base))
	if err != nil {
		return fmt.Errorf("the config Nebula runs: %w", err)
	}
	cur := exitOverlayOf(running)
	if cur.equal(o) {
		return nil
	}
	next := stripExitOverlay(running)
	add := o
	if cur.Serve == o.Serve && slices.Equal(cur.Gateway, o.Gateway) {
		add.Serve, add.Gateway = false, nil // the rules are there
	} else {
		// The firewall the network has without the overlay's rules: the
		// blocked one, or nebula.yaml's (the policy, when one applied).
		if conf.isBlocked() {
			if next["firewall"], err = blockedFirewall(); err != nil {
				return err
			}
		} else {
			disk, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			onDisk, err := parseNebulaYAML(disk)
			if err != nil {
				return fmt.Errorf("nebula.yaml: %w", err)
			}
			if onDisk["firewall"] == nil {
				return errors.New("nebula.yaml has no firewall section")
			}
			next["firewall"] = onDisk["firewall"]
		}
	}
	applyExitOverlay(next, add)
	text, err := yaml.Marshal(next)
	if err != nil {
		return err
	}
	if _, err := ctrl.CheckFirewall(string(text)); err != nil {
		return fmt.Errorf("Nebula refuses it: %w", err)
	}
	return reloadInPlace(inst, conf, base, string(text), conf.isBlocked())
}

// --- the device's one exit, across its networks ---

// exitOwner is the network whose exit this device uses, "" for none: one
// at a time (decision 11).
var exitOwner struct {
	sync.Mutex
	name string
}

// claimExitUse makes inst the network whose exit this device uses; an error
// when another network's is in use.
func claimExitUse(inst *meshInstance) error {
	exitOwner.Lock()
	defer exitOwner.Unlock()
	if exitOwner.name != "" && exitOwner.name != inst.name() {
		return fmt.Errorf("this device already sends its traffic through the exit node of network %q", exitOwner.name)
	}
	exitOwner.name = inst.name()
	return nil
}

// releaseExitUse reports whether inst set up the system's exit state, and
// no longer owns it.
func releaseExitUse(inst *meshInstance) bool {
	exitOwner.Lock()
	defer exitOwner.Unlock()
	if exitOwner.name != inst.name() {
		return false
	}
	exitOwner.name = ""
	return true
}

func exitInUse() bool {
	exitOwner.Lock()
	defer exitOwner.Unlock()
	return exitOwner.name != ""
}

// exitChosen reports whether an enrollment of this device other than skip
// chose an exit ("" for any).
func exitChosen(skip string) bool {
	if configDir == "" {
		return false
	}
	files, _ := filepath.Glob(filepath.Join(configDir, "*", exitFileName))
	for _, f := range files {
		dir := filepath.Dir(f)
		if skip != "" && filepath.Base(dir) == skip {
			continue
		}
		if loadExitChoice(dir).Via != "" {
			return true
		}
	}
	return false
}

// exitLeftovers: what an agent that stopped without its teardown (a crash,
// a kill) left of a user's state goes once no enrollment chose an exit; one
// that did sets up the same state, and leaves it the usual way.
var exitLeftovers struct {
	sync.Mutex
	done bool
}

func clearExitLeftovers() {
	exitLeftovers.Lock()
	defer exitLeftovers.Unlock()
	if exitLeftovers.done || exitInUse() || exitChosen("") {
		return
	}
	exitLeftovers.done = true
	if exitLeftoversPresent() {
		log.Printf("[exit] taking down what an exit left")
		if err := exitUseDown(nil, ""); err != nil {
			log.Printf("[exit] %v", err)
		}
	}
}

// exitInstances are the instances that reconciled, by name: a macOS rebind
// covers every network's socket.
var exitInstances sync.Map

// exitSystemUse sets up, or takes down, this device's use of an exit
// through the network's interface.
func exitSystemUse(inst *meshInstance, k *kernelTunMeshService, plan exitPlan) error {
	dev := k.DevName()
	if !plan.Use {
		if releaseExitUse(inst) {
			inst.exitRt.mu.Lock()
			inst.exitRt.used = exitUseState{}
			inst.exitRt.mu.Unlock()
			err := errors.Join(setExitDNS(inst, dev, netip.Addr{}), exitUseDown(inst, dev))
			reconcileOthers(inst)
			return err
		}
		clearExitLeftovers()
		return nil
	}
	first := !exitInUse()
	if err := claimExitUse(inst); err != nil {
		return err
	}
	if first {
		reconcileOthers(inst)
	}
	if dev == "" {
		return errors.New("the network's interface is not known")
	}
	want := exitUseState{svc: k, dev: dev, via: plan.Via}
	inst.exitRt.mu.Lock()
	same := inst.exitRt.used == want
	inst.exitRt.mu.Unlock()
	if !same {
		if err := exitUseUp(inst, dev, plan.Via); err != nil {
			return err
		}
		inst.exitRt.mu.Lock()
		inst.exitRt.used = want
		inst.exitRt.mu.Unlock()
	}
	if plan.Via.IsValid() {
		return setExitDNS(inst, dev, plan.Via)
	}
	return nil
}

// reconcileOthers brings the device's other networks in line after this
// one began or stopped using an exit: their Nebula's mark (Linux), their
// socket's interface (macOS).
func reconcileOthers(inst *meshInstance) {
	exitInstances.Range(func(k, v any) bool {
		other := v.(*meshInstance)
		if other == inst {
			return true
		}
		go func() {
			other.startMu.Lock()
			defer other.startMu.Unlock()
			if err := reconcileExit(other); err != nil && !errors.Is(err, errNotLive) {
				log.Printf("[exit %s] %v", other.name(), err)
			}
		}()
		return true
	})
}

// exitUseState is what exitUseUp last set up for an instance.
type exitUseState struct {
	svc meshService
	dev string
	via netip.Addr
}

// exitServeState is what exitServeUp last set up for an instance; nat is
// its serveNAT, printed.
type exitServeState struct {
	svc meshService
	dev string
	nat string
}

// exitSystemServe sets up, or takes down, forwarding for the network: to
// the internet for an exit (exit), to the subnets of a gateway. err: the
// forwarding, which both need; dnsErr: the DNS of an exit.
func exitSystemServe(inst *meshInstance, k *kernelTunMeshService, exit bool, subnets []netip.Prefix) (err, dnsErr error) {
	if !exit && len(subnets) == 0 {
		exitStopServe(inst)
		return nil, nil
	}
	dev := k.DevName()
	if dev == "" {
		return errors.New("the network's interface is not known"), nil
	}
	nat := serveNAT{VPN: inst.meshSubnet()}
	if !nat.VPN.IsValid() {
		return errors.New("the network's address range is not known"), nil
	}
	if exit {
		if nat.Phys, err = physicalInterface(extractHost(inst.endpoint())); err != nil {
			return fmt.Errorf("the interface to the internet: %w", err), nil
		}
	}
	if runtime.GOOS == "darwin" {
		// pf rewrites by the interface a packet leaves by: each subnet's own
		// route, never the exit's default route. A subnet with no interface is
		// left out, not a reason to stop the rest of the forwarding.
		nats, skipped := subnetNATFor(subnets, subnetInterface)
		nat.Subnets = nats
		for _, s := range skipped {
			log.Printf("[exit %s] subnet %s: no interface to it, not forwarded", inst.name(), s)
		}
	}
	want := exitServeState{svc: k, dev: dev, nat: fmt.Sprint(nat)}
	inst.exitRt.mu.Lock()
	same := inst.exitRt.served == want
	inst.exitRt.mu.Unlock()
	if same {
		return nil, nil
	}
	if err := exitServeUp(inst, dev, nat); err != nil {
		return err, nil
	}
	if exit {
		if err := startExitDNS(inst, k); err != nil {
			return nil, err
		}
	} else {
		stopExitDNS(inst)
	}
	inst.exitRt.mu.Lock()
	inst.exitRt.served = want
	inst.exitRt.mu.Unlock()
	return nil, nil
}

// exitStopServe takes down what exitSystemServe set up. Idempotent.
func exitStopServe(inst *meshInstance) {
	inst.exitRt.mu.Lock()
	served := inst.exitRt.served
	inst.exitRt.served = exitServeState{}
	inst.exitRt.mu.Unlock()
	stopExitDNS(inst)
	if served.svc != nil {
		if err := exitServeDown(inst, served.dev); err != nil {
			log.Printf("[exit %s] stop forwarding: %v", inst.name(), err)
		}
	}
}

// setExitDNS points the system's DNS at the exit via, or back where the
// network had it (via not valid). Under dnsMu, so that the network's own
// split DNS (configureSplitDNS) and this one apply in order.
func setExitDNS(inst *meshInstance, dev string, via netip.Addr) error {
	inst.dnsMu.Lock()
	defer inst.dnsMu.Unlock()
	inst.exitRt.mu.Lock()
	cur := inst.exitRt.dns
	inst.exitRt.mu.Unlock()
	if cur == via {
		return nil
	}
	var err error
	if via.IsValid() {
		err = exitDNSUp(inst, dev, via)
	} else {
		err = exitDNSDown(inst, dev)
	}
	if err != nil {
		return fmt.Errorf("DNS: %w", err)
	}
	inst.exitRt.mu.Lock()
	inst.exitRt.dns = via
	inst.exitRt.mu.Unlock()
	return nil
}

// reapplyExitDNS is called by configureSplitDNS, which holds dnsMu, after
// it registered the mesh's own DNS: the exit's goes over it again.
func reapplyExitDNS(inst *meshInstance) {
	inst.exitRt.mu.Lock()
	via := inst.exitRt.dns
	inst.exitRt.mu.Unlock()
	if !via.IsValid() {
		return
	}
	svc := inst.liveSvc()
	if svc == nil || svc.DevName() == "" {
		return
	}
	if err := exitDNSUp(inst, svc.DevName(), via); err != nil {
		log.Printf("[exit %s] DNS: %v", inst.name(), err)
	}
}

// exitAfterStart brings a network that just started in line: its interface
// is new, so whatever the last one had is set up again. From setSvc.
func exitAfterStart(inst *meshInstance) {
	inst.startMu.Lock()
	defer inst.startMu.Unlock()
	inst.exitRt.mu.Lock()
	inst.exitRt.used, inst.exitRt.served, inst.exitRt.dns = exitUseState{}, exitServeState{}, netip.Addr{}
	inst.exitRt.mu.Unlock()
	stopExitDNS(inst)
	if err := reconcileExit(inst); err != nil && !errors.Is(err, errNotLive) {
		log.Printf("[exit %s] %v", inst.name(), err)
	}
	go tryExit(inst) // a choice made while it started
}

// closeExit takes down what inst set up for exits; from close().
func closeExit(inst *meshInstance) {
	exitInstances.Delete(inst.name())
	exitStopServe(inst)
	if releaseExitUse(inst) {
		var dev string
		inst.exitRt.mu.Lock()
		dev, inst.exitRt.used, inst.exitRt.dns = inst.exitRt.used.dev, exitUseState{}, netip.Addr{}
		inst.exitRt.mu.Unlock()
		if err := exitDNSDown(inst, dev); err != nil {
			log.Printf("[exit %s] DNS: %v", inst.name(), err)
		}
		if err := exitUseDown(inst, dev); err != nil {
			log.Printf("[exit %s] %v", inst.name(), err)
		}
	}
}

// --- the local API ---

// ExitNodeStatus is the exit part of an enrollment's /local/status.
type ExitNodeStatus struct {
	// Offered: the network offers this device as an exit node; Serving: it
	// forwards now; Reason: why an offered device does not.
	Offered bool   `json:"offered"`
	Serving bool   `json:"serving"`
	Reason  string `json:"reason,omitempty"`
	// The exit this device uses on this network ("" for none), its name,
	// and its state: ready, offline, gone, failed (Error says why) or "".
	// Error without Via: why the last one chosen was turned off again.
	Via     string `json:"via"`
	ViaName string `json:"viaName,omitempty"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
	// Choices are the exit nodes of the network.
	Choices []ExitChoice `json:"choices"`
}

// ExitChoice is one exit node of the network: state ready or offline.
type ExitChoice struct {
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
	State  string `json:"state"`
}

// exitNodeStatus is the exit part of /local/status for the enrollment in
// dir; inst is nil when the network does not run.
func exitNodeStatus(dir string, inst *meshInstance) *ExitNodeStatus {
	c := loadExitChoice(dir)
	st := &ExitNodeStatus{Offered: c.Offer, Via: c.Via, ViaName: c.Name, State: c.State, Choices: []ExitChoice{}}
	if c.Via == "" {
		st.State = ""
	}
	if inst == nil {
		return st
	}
	plan := planExit(c, exitEnvFor(dir, isKernelSvc(inst.liveSvc())))
	inst.exitRt.mu.Lock()
	st.Serving = inst.exitRt.serving
	useErr := inst.exitRt.useErr
	inst.exitRt.mu.Unlock()
	st.Reason = plan.Reason
	if plan.Serve && !st.Serving && c.Offer {
		st.Reason = "failed"
	}
	if useErr == "" {
		useErr = plan.Err
	}
	if c.Via != "" && useErr != "" {
		st.State, st.Error = "failed", useErr
	}
	if _, _, undone := inst.exitTrial.state(); c.Via == "" && undone != nil {
		st.Error = undone.Error()
	}
	st.Choices = exitChoices(inst)
	return st
}

// exitChoices are the exit nodes of inst's network, from the last
// heartbeat's peer list.
func exitChoices(inst *meshInstance) []ExitChoice {
	out := []ExitChoice{}
	inst.peerInfoCache.Range(func(_, v any) bool {
		if e, ok := v.(peerInfoEntry); ok && e.Exit != "" && e.NodeID != "" {
			out = append(out, ExitChoice{NodeID: e.NodeID, Name: e.Name, State: e.Exit})
		}
		return true
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// exitPeer finds the exit node nodeID in inst's peer list.
// A network that does not run has no peer list: nothing is an exit.
func exitPeer(inst *meshInstance, nodeID string) (ip string, e peerInfoEntry, ok bool) {
	if inst == nil {
		return "", peerInfoEntry{}, false
	}
	inst.peerInfoCache.Range(func(k, v any) bool {
		if p, isEntry := v.(peerInfoEntry); isEntry && p.NodeID == nodeID && p.Exit != "" {
			ip, e, ok = k.(string), p, true
			return false
		}
		return true
	})
	return ip, e, ok
}

// chooseExit saves via as the exit of the network in dir, chosen now on
// this device, and applies it when the network runs (inst not nil). On macOS
// an exit that names don't resolve through is not kept (errExitUndone); that
// takes up to some twenty seconds to tell.
func chooseExit(dir string, inst *meshInstance, via string) error {
	c := loadExitChoice(dir)
	c.Via, c.SetAt, c.State, c.VpnIP, c.Name = via, time.Now().UnixMilli(), "", "", ""
	if via != "" {
		ip, e, ok := exitPeer(inst, via)
		if !ok {
			return errNotAnExit
		}
		c.State, c.VpnIP, c.Name = e.Exit, ip, e.Name
	}
	if err := saveExitChoice(dir, c); err != nil {
		return fmt.Errorf("%w: %v", errSwitchNotSaved, err)
	}
	if inst == nil {
		return errNotLive
	}
	inst.startMu.Lock()
	inst.exitTrial.chosen(via)
	gen, _, _ := inst.exitTrial.state()
	err := reconcileExit(inst)
	inst.startMu.Unlock()
	inst.signalHeartbeat()
	if err == nil && via != "" {
		err = tryChosen(inst, gen)
	}
	return err
}

var errNotAnExit = errors.New("that device is not an exit node of this network")
