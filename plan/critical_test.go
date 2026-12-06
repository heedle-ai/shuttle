package plan_test

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/heedle-ai/shuttle/plan"
)

// timed is a plan with a duration for each node: what CriticalPath takes.
type timed struct {
	p plan.Plan
	d map[plan.NodeID]time.Duration
}

// step is one node that takes took.
func step(id string, took time.Duration) timed {
	return timed{
		p: plan.Plan{Nodes: []plan.Node{{ID: plan.NodeID(id), Activity: plan.EchoName}}},
		d: map[plan.NodeID]time.Duration{plan.NodeID(id): took},
	}
}

// sources are the nodes of p that require nothing.
func sources(p plan.Plan) []plan.NodeID {
	var out []plan.NodeID
	for _, n := range p.Nodes {
		if len(n.Requires) == 0 {
			out = append(out, n.ID)
		}
	}
	return out
}

// par is a and b side by side: neither requires anything of the other.
func par(a, b timed) timed {
	out := timed{d: map[plan.NodeID]time.Duration{}}
	out.p.Nodes = append(append([]plan.Node{}, a.p.Nodes...), b.p.Nodes...)
	for _, m := range []map[plan.NodeID]time.Duration{a.d, b.d} {
		for id, took := range m {
			out.d[id] = took
		}
	}
	return out
}

// pipe is a, then b: every node b starts with requires every node a ends
// with, as draft compiles (pipe a b).
func pipe(a, b timed) timed {
	out := par(a, timed{})
	first := map[plan.NodeID]bool{}
	for _, id := range sources(b.p) {
		first[id] = true
	}
	for _, n := range b.p.Nodes {
		if first[n.ID] {
			n.Requires = append([]plan.NodeID{}, a.p.Leaves()...)
		}
		out.p.Nodes = append(out.p.Nodes, n)
	}
	for id, took := range b.d {
		out.d[id] = took
	}
	return out
}

// randomTimed is a random composition of up to 2^depth steps, each taking
// up to a minute, with node IDs from *next on.
func randomTimed(r *rand.Rand, depth int, next *int) timed {
	if depth == 0 || r.Intn(4) == 0 {
		*next++
		return step(fmt.Sprintf("n%d", *next), time.Duration(r.Intn(60_000))*time.Millisecond)
	}
	a, b := randomTimed(r, depth-1, next), randomTimed(r, depth-1, next)
	if r.Intn(2) == 0 {
		return pipe(a, b)
	}
	return par(a, b)
}

func criticalPath(t *testing.T, x timed) ([]plan.NodeID, time.Duration) {
	t.Helper()
	path, length, err := x.p.CriticalPath(x.d)
	if err != nil {
		t.Fatalf("%v: %+v", err, x.p)
	}
	return path, length
}

// isChain checks path is a chain of p (each node requires the one before
// it) whose durations add up to length.
func isChain(x timed, path []plan.NodeID, length time.Duration) error {
	if len(path) == 0 {
		return fmt.Errorf("an empty path")
	}
	var sum time.Duration
	for i, id := range path {
		n, ok := x.p.Node(id)
		if !ok {
			return fmt.Errorf("the path names %q, which the plan doesn't have", id)
		}
		if i > 0 {
			requires := false
			for _, req := range n.Requires {
				requires = requires || req == path[i-1]
			}
			if !requires {
				return fmt.Errorf("%q doesn't require %q, the node before it on the path", id, path[i-1])
			}
		}
		sum += x.d[id]
	}
	if sum != length {
		return fmt.Errorf("the path's nodes take %s together, but its length is %s", sum, length)
	}
	return nil
}

// TestLaw_CriticalPathIsBounded: the long pole is never shorter than any
// single node and never longer than every node together, and it is a
// real chain of the plan whose durations add up to its length. 300
// random compositions.
func TestLaw_CriticalPathIsBounded(t *testing.T) {
	r := rand.New(rand.NewSource(12))
	for i := 0; i < 300; i++ {
		next := 0
		x := randomTimed(r, 4, &next)
		path, length := criticalPath(t, x)
		var sum time.Duration
		for id, took := range x.d {
			sum += took
			if length < took {
				t.Fatalf("the long pole is %s, shorter than node %s alone (%s): %+v", length, id, took, x.p)
			}
		}
		if length > sum {
			t.Fatalf("the long pole is %s, longer than every node together (%s): %+v", length, sum, x.p)
		}
		if err := isChain(x, path, length); err != nil {
			t.Fatalf("%v: %v in %+v", err, path, x.p)
		}
	}
}

// TestLaw_CriticalPathOfAPipeIsTheSum: the long pole of a, then b, is
// a's plus b's, so for steps one after another it is all of them added
// up, in order. 300 random compositions.
func TestLaw_CriticalPathOfAPipeIsTheSum(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	for i := 0; i < 300; i++ {
		next := 0
		a, b := randomTimed(r, 3, &next), randomTimed(r, 3, &next)
		_, la := criticalPath(t, a)
		_, lb := criticalPath(t, b)
		if _, got := criticalPath(t, pipe(a, b)); got != la+lb {
			t.Fatalf("pipe: %s, want %s + %s", got, la, lb)
		}
	}
	var chain timed
	var want []plan.NodeID
	var sum time.Duration
	for i, took := range []time.Duration{3 * time.Second, 0, 40 * time.Millisecond, 2 * time.Minute} {
		s := step(fmt.Sprintf("s%d", i), took)
		if i == 0 {
			chain = s
		} else {
			chain = pipe(chain, s)
		}
		want, sum = append(want, plan.NodeID(fmt.Sprintf("s%d", i))), sum+took
	}
	if path, length := criticalPath(t, chain); length != sum || !reflect.DeepEqual(path, want) {
		t.Errorf("four steps one after another: %v in %s, want all of %v in %s", path, length, want, sum)
	}
}

// TestLaw_CriticalPathOfAParIsTheLongest: the long pole of a beside b is
// the longer of a's and b's, so for steps side by side it is the longest
// of them alone. 300 random compositions.
func TestLaw_CriticalPathOfAParIsTheLongest(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 300; i++ {
		next := 0
		a, b := randomTimed(r, 3, &next), randomTimed(r, 3, &next)
		_, la := criticalPath(t, a)
		_, lb := criticalPath(t, b)
		if _, got := criticalPath(t, par(a, b)); got != max(la, lb) {
			t.Fatalf("par: %s, want the longer of %s and %s", got, la, lb)
		}
	}
	side := par(par(step("a", 3*time.Second), step("b", 2*time.Minute)), step("c", 40*time.Millisecond))
	if path, length := criticalPath(t, side); length != 2*time.Minute || !reflect.DeepEqual(path, []plan.NodeID{"b"}) {
		t.Errorf("three steps side by side: %v in %s, want b alone in 2m0s", path, length)
	}
}

// TestInv_CriticalPathIsAFunctionOfTheGraph: the long pole depends only
// on the graph and the durations, never on the order nodes or their
// Requires are listed in; of two chains equally long it follows the node
// whose ID sorts first. A node with no duration takes none, and a
// duration for a node the plan doesn't have changes nothing.
func TestInv_CriticalPathIsAFunctionOfTheGraph(t *testing.T) {
	nodes := []plan.Node{
		{ID: "a", Activity: plan.EchoName}, {ID: "b", Activity: plan.EchoName},
		{ID: "c", Activity: plan.EchoName, Requires: []plan.NodeID{"a"}},
		{ID: "d", Activity: plan.EchoName, Requires: []plan.NodeID{"a", "b"}},
		{ID: "e", Activity: plan.EchoName, Requires: []plan.NodeID{"c", "d"}},
		{ID: "f", Activity: plan.EchoName},
	}
	// a;c;e, a;d;e and b;d;e all take 6s: the pole follows a, then c.
	d := map[plan.NodeID]time.Duration{"a": 2 * time.Second, "b": 2 * time.Second, "c": 3 * time.Second, "d": 3 * time.Second, "e": time.Second, "ghost": time.Hour}
	want, length, err := plan.Plan{Nodes: nodes}.CriticalPath(d)
	if err != nil || length != 6*time.Second || !reflect.DeepEqual(want, []plan.NodeID{"a", "c", "e"}) {
		t.Fatalf("%v in %s (%v), want a, c, e in 6s", want, length, err)
	}
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 200; i++ {
		shuffled := make([]plan.Node, len(nodes))
		for j, n := range nodes {
			n.Requires = append([]plan.NodeID{}, n.Requires...)
			r.Shuffle(len(n.Requires), func(a, b int) { n.Requires[a], n.Requires[b] = n.Requires[b], n.Requires[a] })
			shuffled[j] = n
		}
		r.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		got, l, err := plan.Plan{Nodes: shuffled}.CriticalPath(d)
		if err != nil || l != length || !reflect.DeepEqual(got, want) {
			t.Fatalf("order %v gave %v in %s (%v), want %v in %s", shuffled, got, l, err, want, length)
		}
	}
	// With no durations at all, every chain takes no time: still a chain.
	path, l, err := plan.Plan{Nodes: nodes}.CriticalPath(nil)
	if err != nil || l != 0 || len(path) == 0 {
		t.Errorf("no durations: %v in %s (%v)", path, l, err)
	}
}

// TestInv_CriticalPathOfEqualLeavesFollowsTheFirst: of two chains equally
// long that end at different leaves, the long pole is the one whose leaf's
// ID sorts first, whatever order the nodes are listed in. (A tie inside a
// chain is TestInv_CriticalPathIsAFunctionOfTheGraph's.)
func TestInv_CriticalPathOfEqualLeavesFollowsTheFirst(t *testing.T) {
	nodes := []plan.Node{
		{ID: "a", Activity: plan.EchoName},
		{ID: "x", Activity: plan.EchoName, Requires: []plan.NodeID{"a"}},
		{ID: "y", Activity: plan.EchoName, Requires: []plan.NodeID{"a"}},
		{ID: "z", Activity: plan.EchoName},
		{ID: "short", Activity: plan.EchoName},
	}
	// a;x, a;y and z alone all take 5s, and each ends at a leaf of its own.
	d := map[plan.NodeID]time.Duration{"a": 2 * time.Second, "x": 3 * time.Second, "y": 3 * time.Second, "z": 5 * time.Second, "short": time.Second}
	want := []plan.NodeID{"a", "x"}
	r := rand.New(rand.NewSource(2))
	for i := 0; i < 50; i++ {
		shuffled := append([]plan.Node{}, nodes...)
		r.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		got, length, err := plan.Plan{Nodes: shuffled}.CriticalPath(d)
		if err != nil || length != 5*time.Second || !reflect.DeepEqual(got, want) {
			t.Fatalf("order %v gave %v in %s (%v), want %v in 5s", shuffled, got, length, err, want)
		}
	}
	// With no durations every leaf ties at nothing: still the first.
	if got, length, err := (plan.Plan{Nodes: nodes}).CriticalPath(nil); err != nil || length != 0 || !reflect.DeepEqual(got, []plan.NodeID{"short"}) {
		t.Errorf("no durations: %v in %s (%v), want short alone", got, length, err)
	}
}

// TestInv_CriticalPathRefusesWhatItCantAdd: a plan that isn't valid (no
// nodes, a cycle, a node requiring one that isn't there), a negative
// duration, and durations too long to add up are errors, never a wrong
// length.
func TestInv_CriticalPathRefusesWhatItCantAdd(t *testing.T) {
	two := plan.Plan{Nodes: []plan.Node{{ID: "a", Activity: plan.EchoName}, {ID: "b", Activity: plan.EchoName, Requires: []plan.NodeID{"a"}}}}
	const longest = time.Duration(1<<63 - 1)
	for _, tc := range []struct {
		name string
		p    plan.Plan
		d    map[plan.NodeID]time.Duration
		want string
	}{
		{"no nodes", plan.Plan{}, nil, "no nodes"},
		{"a cycle", plan.Plan{Nodes: []plan.Node{{ID: "a", Activity: plan.EchoName, Requires: []plan.NodeID{"b"}}, {ID: "b", Activity: plan.EchoName, Requires: []plan.NodeID{"a"}}}}, nil, "cycle"},
		{"an unknown node", plan.Plan{Nodes: []plan.Node{{ID: "a", Activity: plan.EchoName, Requires: []plan.NodeID{"ghost"}}}}, nil, "unknown node"},
		{"a negative duration", two, map[plan.NodeID]time.Duration{"b": -time.Nanosecond}, `node "b" has a negative duration`},
		{"too long to add up", two, map[plan.NodeID]time.Duration{"a": longest, "b": time.Nanosecond}, "too long to add up"},
	} {
		path, length, err := tc.p.CriticalPath(tc.d)
		if err == nil || !strings.Contains(err.Error(), tc.want) || path != nil || length != 0 {
			t.Errorf("%s: %v in %s, error %v; want an error saying %q", tc.name, path, length, err, tc.want)
		}
	}
	// Just short of too long is fine, and exact.
	if _, length, err := two.CriticalPath(map[plan.NodeID]time.Duration{"a": longest - 1, "b": time.Nanosecond}); err != nil || length != longest {
		t.Errorf("the longest durations that fit: %s (%v)", length, err)
	}
}

// fuzzPlan reads a small plan and its durations from data: up to 8
// nodes, each requiring any of the nodes before it, so there is no cycle.
func fuzzPlan(data []byte) timed {
	x := timed{d: map[plan.NodeID]time.Duration{}}
	n := 1
	if len(data) > 0 {
		n = 1 + int(data[0])%8
	}
	at := func(i int) byte {
		if i < len(data) {
			return data[i]
		}
		return 0
	}
	for i := 0; i < n; i++ {
		node := plan.Node{ID: plan.NodeID(fmt.Sprintf("n%d", i)), Activity: plan.EchoName}
		for j := 0; j < i; j++ {
			if at(1+2*i)&(1<<j) != 0 {
				node.Requires = append(node.Requires, plan.NodeID(fmt.Sprintf("n%d", j)))
			}
		}
		x.p.Nodes = append(x.p.Nodes, node)
		x.d[node.ID] = time.Duration(at(2+2*i)) * time.Second
	}
	return x
}

// FuzzCriticalPath checks CriticalPath against every chain of a small
// plan, each one walked: none is longer than the long pole, and the long
// pole is one of them.
func FuzzCriticalPath(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0, 0, 9})                                           // one node
	f.Add([]byte{2, 0, 5, 1, 7, 2, 2})                               // a pipe of three
	f.Add([]byte{3, 0, 5, 0, 7, 0, 2, 7, 1})                         // a par of three, then a join
	f.Add([]byte{7, 0, 1, 1, 9, 1, 2, 6, 3, 8, 4, 31, 5, 3, 0, 255}) // a tangle
	f.Add([]byte{5, 0, 4, 0, 4, 3, 0, 3, 0, 12, 6, 16, 6})           // equal chains
	f.Fuzz(func(t *testing.T, data []byte) {
		x := fuzzPlan(data)
		path, length := criticalPath(t, x)
		if err := isChain(x, path, length); err != nil {
			t.Fatalf("%v: %v in %+v", err, path, x.p)
		}
		dependents := map[plan.NodeID][]plan.NodeID{}
		for _, n := range x.p.Nodes {
			for _, req := range n.Requires {
				dependents[req] = append(dependents[req], n.ID)
			}
		}
		var longest time.Duration
		var walk func(id plan.NodeID, sofar time.Duration)
		walk = func(id plan.NodeID, sofar time.Duration) {
			sofar += x.d[id]
			longest = max(longest, sofar)
			for _, next := range dependents[id] {
				walk(next, sofar)
			}
		}
		for _, n := range x.p.Nodes {
			walk(n.ID, 0)
		}
		if length != longest {
			t.Fatalf("CriticalPath says %s (%v), but walking every chain finds %s: %+v %v", length, path, longest, x.p, x.d)
		}
	})
}

// A plan's long pole: fetch, then two steps side by side, then a report.
func ExamplePlan_CriticalPath() {
	p := plan.Plan{Nodes: []plan.Node{
		{ID: "fetch", Activity: "Fetch"},
		{ID: "resize", Activity: "Resize", Requires: []plan.NodeID{"fetch"}},
		{ID: "caption", Activity: "Caption", Requires: []plan.NodeID{"fetch"}},
		{ID: "report", Activity: "Report", Requires: []plan.NodeID{"resize", "caption"}},
	}}
	path, length, err := p.CriticalPath(map[plan.NodeID]time.Duration{
		"fetch":   4 * time.Second,
		"resize":  2 * time.Second,
		"caption": 30 * time.Second,
		"report":  time.Second,
	})
	fmt.Println(path, length, err)
	// Output: [fetch caption report] 35s <nil>
}
