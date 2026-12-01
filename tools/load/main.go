// Command load measures what a gate and its headscale spend as nodes
// join, to say how many tabs one machine might hold.
//
// It starts a gate on loopback with the dev door, then joins nodes in
// steps. The nodes are ordinary ones in this process, told to use the
// relay only, as a tab must. At each step it writes one row: what the
// gate and headscale have used so far, what the next few joins cost, and
// how long a request between two nodes takes.
//
//	go run -tags ts_omit_logtail ./tools/load \
//	    --gate result/bin/tabnet --headscale "$(command -v headscale)" \
//	    --steps 25,50,100,200 --out load.csv
//
// What it does not measure: a browser. A tab's node is the same program
// compiled to WebAssembly and runs on the page's one thread, and nothing
// here says what a tab can keep up with.
package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"tailscale.com/envknob"

	"github.com/fzakaria/tabnet/internal/node"
)

const (
	// pingPath is the one path every node answers.
	pingPath = "/ping"

	// guardHeader and guardValue are what the gate wants on a join.
	guardHeader = "X-Tabnet"
	guardValue  = "1"

	// unlimited is given to the gate for both of its limits, so that the
	// limits are never what a step runs into.
	unlimited = "1000000"

	// joinTimeout bounds one node's join, and gateTimeout the gate's
	// start.
	joinTimeout = 3 * time.Minute
	gateTimeout = 60 * time.Second

	// settleWindow is how long the gate and headscale must use almost
	// nothing before a step is taken to have settled, settleLimit the
	// longest a step waits for that, and settledCores what "almost
	// nothing" is.
	settleWindow = 3 * time.Second
	settleLimit  = 3 * time.Minute
	settledCores = 0.05

	// idleWindow is how long the settled network is watched for what it
	// uses when nothing happens.
	idleWindow = 20 * time.Second

	// measuredJoins is how many joins at the end of each step are made
	// one at a time, with nothing else going on, to cost a single join.
	measuredJoins = 3

	// pingPairs is how many pairs of nodes make a request at each step.
	pingPairs = 30

	// pingTimeout bounds one request between two nodes.
	pingTimeout = 60 * time.Second

	// clockTicksPerSecond is the unit of the CPU times in /proc, which
	// is 100 on every Linux this runs on.
	clockTicksPerSecond = 100

	// utimeField and stimeField are where a process's CPU times are in
	// /proc/<pid>/stat, counted from the field after the command's name.
	utimeField = 11
	stimeField = 12

	// bytesPerMB turns a size into megabytes.
	bytesPerMB = 1 << 20
)

// process is one program whose use of the machine is sampled.
type process struct {
	pid int
}

// cpuSeconds is the CPU time the process has used since it started.
func (p process) cpuSeconds() (float64, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", p.pid))
	if err != nil {
		return 0, err
	}

	// The command's name is in brackets and may hold spaces, so the
	// fields are counted from after the closing bracket.
	_, rest, found := strings.Cut(string(stat), ") ")
	if !found {
		return 0, fmt.Errorf("unexpected /proc/%d/stat", p.pid)
	}
	fields := strings.Fields(rest)
	if len(fields) <= stimeField {
		return 0, fmt.Errorf("short /proc/%d/stat", p.pid)
	}

	user, err := strconv.ParseFloat(fields[utimeField], 64)
	if err != nil {
		return 0, err
	}
	system, err := strconv.ParseFloat(fields[stimeField], 64)
	if err != nil {
		return 0, err
	}
	return (user + system) / clockTicksPerSecond, nil
}

// residentMB is the memory the process holds now.
func (p process) residentMB() (float64, error) {
	statm, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", p.pid))
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(statm))
	if len(fields) < 2 {
		return 0, fmt.Errorf("short /proc/%d/statm", p.pid)
	}

	pages, err := strconv.ParseFloat(fields[1], 64)
	if err != nil {
		return 0, err
	}
	return pages * float64(os.Getpagesize()) / bytesPerMB, nil
}

// childOf is the first process whose parent is pid, which for a gate is
// its headscale.
func childOf(pid int) (process, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return process{}, err
	}

	for _, entry := range entries {
		candidate, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", candidate))
		if err != nil {
			continue
		}
		_, rest, found := strings.Cut(string(stat), ") ")
		if !found {
			continue
		}

		// The field after the state is the parent.
		fields := strings.Fields(rest)
		if len(fields) > 1 && fields[1] == strconv.Itoa(pid) {
			return process{pid: candidate}, nil
		}
	}
	return process{}, fmt.Errorf("process %d has no child", pid)
}

// network is the gate under test and the nodes joined to it.
type network struct {
	gateURL   string
	gate      process
	headscale process
	dir       string

	mu    sync.Mutex
	nodes []*member
}

// member is one joined node and its address on the network.
type member struct {
	node *node.Node
	addr string
}

// both is the CPU time the gate and headscale have used between them.
func (n *network) both() (float64, error) {
	gate, err := n.gate.cpuSeconds()
	if err != nil {
		return 0, err
	}
	headscale, err := n.headscale.cpuSeconds()
	if err != nil {
		return 0, err
	}
	return gate + headscale, nil
}

// join signs a new visitor in at the dev door, asks for a key and starts
// a node with the key, as a tab does. It returns how long that took.
func (n *network) join(index int) (time.Duration, error) {
	started := time.Now()
	login := fmt.Sprintf("load%05d", index)

	jar, err := cookiejar.New(nil)
	if err != nil {
		return 0, err
	}
	browser := &http.Client{Jar: jar, Timeout: joinTimeout}

	// The dev door's form.
	response, err := browser.PostForm(n.gateURL+"/door/dev", url.Values{"login": {login}})
	if err != nil {
		return 0, fmt.Errorf("sign in as %s: %w", login, err)
	}
	response.Body.Close()

	// The key.
	request, err := http.NewRequest(http.MethodPost, n.gateURL+"/api/join", nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set(guardHeader, guardValue)
	response, err = browser.Do(request)
	if err != nil {
		return 0, fmt.Errorf("join as %s: %w", login, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		return 0, fmt.Errorf("join as %s: %s: %s", login, response.Status, strings.TrimSpace(string(body)))
	}

	var key struct {
		ControlURL string `json:"controlURL"`
		AuthKey    string `json:"authKey"`
		Hostname   string `json:"hostname"`
	}
	if err := json.NewDecoder(response.Body).Decode(&key); err != nil {
		return 0, err
	}

	// The node. Each needs a directory of its own, which it leaves empty.
	dir := filepath.Join(n.dir, login)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), joinTimeout)
	defer cancel()

	joined, err := node.Start(ctx, node.Config{
		ControlURL: key.ControlURL,
		AuthKey:    key.AuthKey,
		Hostname:   key.Hostname,
		Dir:        dir,
	})
	if err != nil {
		return 0, fmt.Errorf("start %s: %w", login, err)
	}
	go joined.Serve(func(w http.ResponseWriter, r *http.Request, from node.Identity) {
		if r.URL.Path != pingPath {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	status, err := joined.Status(ctx)
	if err != nil {
		return 0, err
	}

	n.mu.Lock()
	n.nodes = append(n.nodes, &member{node: joined, addr: status.Self.Addr})
	n.mu.Unlock()

	return time.Since(started), nil
}

// grow joins nodes, several at once, until the network has target of
// them.
func (n *network) grow(target, concurrency int) error {
	missing := target - len(n.nodes)
	if missing <= 0 {
		return nil
	}

	first := len(n.nodes)
	indexes := make(chan int)
	failures := make(chan error, missing)

	var workers sync.WaitGroup
	for range concurrency {
		workers.Go(func() {
			for index := range indexes {
				if _, err := n.join(index); err != nil {
					failures <- err
				}
			}
		})
	}
	for index := first; index < target; index++ {
		indexes <- index
	}
	close(indexes)
	workers.Wait()

	select {
	case err := <-failures:
		return err
	default:
		return nil
	}
}

// settle waits until the gate and headscale have stopped working on what
// the last joins set off: every node is told of every other, and that
// goes on after the joins return.
func (n *network) settle() error {
	deadline := time.Now().Add(settleLimit)

	for time.Now().Before(deadline) {
		before, err := n.both()
		if err != nil {
			return err
		}
		time.Sleep(settleWindow)
		after, err := n.both()
		if err != nil {
			return err
		}

		if (after-before)/settleWindow.Seconds() < settledCores {
			return nil
		}
	}
	return errors.New("the network did not settle")
}

// row is what one step measured.
type row struct {
	// nodes is how many nodes were joined when the row was taken.
	nodes int

	// gateCPU and headscaleCPU are the CPU seconds each has used since
	// it started, and gateMB and headscaleMB the memory each holds.
	gateCPU, headscaleCPU float64
	gateMB, headscaleMB   float64

	// idleCores is what the two use between them when nothing happens,
	// in cores.
	idleCores float64

	// joinCPUMillis is the CPU the two spent on one more node joining a
	// network of this size, and joinWallMillis how long that join took.
	joinCPUMillis, joinWallMillis float64

	// firstPingMillis is the middle time of a first request between two
	// nodes, and warmPingMillis of the request after.
	firstPingMillis, warmPingMillis float64
}

// median is the middle of some values, or zero for none.
func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	return sorted[len(sorted)/2]
}

// measureJoins joins a few more nodes one at a time, letting the network
// settle after each, and returns the mean CPU and the middle wall time of
// one join.
func (n *network) measureJoins() (cpuMillis, wallMillis float64, err error) {
	var walls []float64
	var cpu float64

	for range measuredJoins {
		before, err := n.both()
		if err != nil {
			return 0, 0, err
		}

		wall, err := n.join(len(n.nodes))
		if err != nil {
			return 0, 0, err
		}
		if err := n.settle(); err != nil {
			return 0, 0, err
		}

		after, err := n.both()
		if err != nil {
			return 0, 0, err
		}
		cpu += after - before
		walls = append(walls, float64(wall.Milliseconds()))
	}

	return cpu / measuredJoins * 1000, median(walls), nil
}

// ping makes a request from one node to another and returns how long the
// request took, in milliseconds.
func ping(from, to *member) (float64, error) {
	client := from.node.Client()
	client.Timeout = pingTimeout

	started := time.Now()
	response, err := client.Get("http://" + to.addr + pingPath)
	if err != nil {
		return 0, err
	}
	response.Body.Close()

	return float64(time.Since(started).Microseconds()) / 1000, nil
}

// measurePings makes a first and a second request between random pairs
// of nodes, and returns the middle time of each.
func (n *network) measurePings() (first, warm float64, err error) {
	var firsts, warms []float64

	for range pingPairs {
		from := n.nodes[rand.IntN(len(n.nodes))]
		to := n.nodes[rand.IntN(len(n.nodes))]
		if from == to {
			continue
		}

		cold, err := ping(from, to)
		if err != nil {
			return 0, 0, err
		}
		again, err := ping(from, to)
		if err != nil {
			return 0, 0, err
		}
		firsts = append(firsts, cold)
		warms = append(warms, again)
	}

	return median(firsts), median(warms), nil
}

// step grows the network to a size and measures it there.
func (n *network) step(target, concurrency int) (row, error) {
	// All but the last few joins are made several at once, to get there.
	if err := n.grow(target-measuredJoins, concurrency); err != nil {
		return row{}, err
	}
	if err := n.settle(); err != nil {
		return row{}, err
	}

	joinCPU, joinWall, err := n.measureJoins()
	if err != nil {
		return row{}, err
	}

	// What the settled network uses when nothing happens.
	before, err := n.both()
	if err != nil {
		return row{}, err
	}
	time.Sleep(idleWindow)
	after, err := n.both()
	if err != nil {
		return row{}, err
	}

	first, warm, err := n.measurePings()
	if err != nil {
		return row{}, err
	}

	result := row{
		nodes:           len(n.nodes),
		idleCores:       (after - before) / idleWindow.Seconds(),
		joinCPUMillis:   joinCPU,
		joinWallMillis:  joinWall,
		firstPingMillis: first,
		warmPingMillis:  warm,
	}
	if result.gateCPU, err = n.gate.cpuSeconds(); err != nil {
		return row{}, err
	}
	if result.headscaleCPU, err = n.headscale.cpuSeconds(); err != nil {
		return row{}, err
	}
	if result.gateMB, err = n.gate.residentMB(); err != nil {
		return row{}, err
	}
	if result.headscaleMB, err = n.headscale.residentMB(); err != nil {
		return row{}, err
	}
	return result, nil
}

// header names the columns of the output, and record is one row of them.
var header = []string{
	"nodes", "gate_cpu_s", "headscale_cpu_s", "gate_mb", "headscale_mb",
	"idle_cores", "join_cpu_ms", "join_wall_ms", "first_ping_ms", "warm_ping_ms",
}

func (r row) record() []string {
	number := func(value float64) string { return strconv.FormatFloat(value, 'f', 3, 64) }

	return []string{
		strconv.Itoa(r.nodes), number(r.gateCPU), number(r.headscaleCPU),
		number(r.gateMB), number(r.headscaleMB), number(r.idleCores),
		number(r.joinCPUMillis), number(r.joinWallMillis),
		number(r.firstPingMillis), number(r.warmPingMillis),
	}
}

// startGate runs a gate on a free loopback port and waits for it to
// answer.
func startGate(gateBinary, headscaleBinary, dir string) (*exec.Cmd, string, error) {
	// A free port, found by taking one and giving it back.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	address := listener.Addr().String()
	listener.Close()

	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, "", err
	}
	gateURL := "http://localhost:" + port

	logFile, err := os.Create(filepath.Join(dir, "gate.log"))
	if err != nil {
		return nil, "", err
	}

	gate := exec.Command(gateBinary,
		"--listen", address,
		"--public-url", gateURL,
		"--data", filepath.Join(dir, "data"),
		"--headscale", headscaleBinary,
		"--door", "dev",
		"--max-nodes", unlimited,
		"--max-nodes-per-user", unlimited,
	)
	gate.Stdout = logFile
	gate.Stderr = logFile
	if err := gate.Start(); err != nil {
		return nil, "", err
	}

	deadline := time.Now().Add(gateTimeout)
	for time.Now().Before(deadline) {
		response, err := http.Get(gateURL + "/api/session")
		if err == nil {
			response.Body.Close()
			return gate, gateURL, nil
		}
		time.Sleep(200 * time.Millisecond)
	}

	gate.Process.Kill()
	return nil, "", errors.New("the gate did not start; see gate.log")
}

// parseSteps turns "25,50,100" into the sizes to measure at.
func parseSteps(setting string) ([]int, error) {
	var steps []int

	for _, part := range strings.Split(setting, ",") {
		size, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", part, err)
		}
		if size <= measuredJoins {
			return nil, fmt.Errorf("step %d is too small: each step measures %d joins", size, measuredJoins)
		}
		steps = append(steps, size)
	}
	return steps, nil
}

func main() {
	gateBinary := flag.String("gate", "result/bin/tabnet", "the gate to measure")
	headscaleBinary := flag.String("headscale", "headscale", "the headscale the gate runs")
	stepSetting := flag.String("steps", "25,50,100,200", "the sizes to measure at, growing")
	concurrency := flag.Int("concurrency", 8, "how many nodes join at once between steps")
	out := flag.String("out", "load.csv", "where the rows go")
	flag.Parse()

	if err := run(*gateBinary, *headscaleBinary, *stepSetting, *out, *concurrency); err != nil {
		log.Fatalf("load: %v", err)
	}
}

func run(gateBinary, headscaleBinary, stepSetting, out string, concurrency int) error {
	steps, err := parseSteps(stepSetting)
	if err != nil {
		return err
	}

	// The gate has no TLS here, so the nodes reach the relay without it,
	// and use the relay even though nodes on one machine could reach
	// each other directly: a tab never can.
	envknob.Setenv("TS_DEBUG_USE_DERP_HTTP", "true")
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")

	dir, err := os.MkdirTemp("", "tabnet-load-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	gate, gateURL, err := startGate(gateBinary, headscaleBinary, dir)
	if err != nil {
		return err
	}
	defer gate.Process.Kill()

	headscale, err := childOf(gate.Process.Pid)
	if err != nil {
		return err
	}
	tested := &network{
		gateURL:   gateURL,
		gate:      process{pid: gate.Process.Pid},
		headscale: headscale,
		dir:       dir,
	}

	file, err := os.Create(out)
	if err != nil {
		return err
	}
	defer file.Close()
	rows := csv.NewWriter(file)
	if err := rows.Write(header); err != nil {
		return err
	}

	for _, size := range steps {
		started := time.Now()
		result, err := tested.step(size, concurrency)
		if err != nil {
			return fmt.Errorf("at %d nodes: %w", size, err)
		}

		// Each row is written as it is measured, so that a run that
		// fails at a large size keeps the smaller ones.
		if err := rows.Write(result.record()); err != nil {
			return err
		}
		rows.Flush()
		if err := rows.Error(); err != nil {
			return err
		}
		log.Printf("%d nodes in %s: %v", size, time.Since(started).Round(time.Second), result.record())
	}

	// The nodes are not closed: with the relay-only setting, closing one
	// does not return (tailscale v1.106.1). They go with this process.
	return nil
}
