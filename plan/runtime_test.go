package plan_test

// Plan.RunTime: how long Workflow takes at given durations. Its tests run
// the real Workflow, in Temporal's test environment and on its clock.
// (The review of roadmap 12, finding B3. timed, step, pipe, par and
// randomTimed are critical_test.go's.)

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/testsuite"

	"github.com/heedle-ai/shuttle/plan"
)

// workflowTakes runs x.p through Workflow with each node's activity
// taking what x.d says on the workflow's clock, and says how long the
// workflow took.
func workflowTakes(t *testing.T, x timed) time.Duration {
	t.Helper()
	ts := &testsuite.WorkflowTestSuite{}
	env := ts.NewTestWorkflowEnvironment()
	registerEcho(env)
	for _, n := range x.p.Nodes {
		id := string(n.ID)
		env.OnActivity(plan.EchoName, mock.Anything, mock.MatchedBy(func(in plan.Input) bool { return in.NodeID == id })).
			Return(id, nil).After(x.d[n.ID])
	}
	env.ExecuteWorkflow(plan.Workflow, x.p)
	var res plan.Result
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("%v: %+v", err, x.p)
	}
	if err := env.GetWorkflowResult(&res); err != nil {
		t.Fatal(err)
	}
	return time.Duration(res.DurationMs) * time.Millisecond
}

func runTime(t *testing.T, x timed) ([]plan.NodeID, time.Duration) {
	t.Helper()
	waits, total, err := x.p.RunTime(x.d)
	if err != nil {
		t.Fatalf("%v: %+v", err, x.p)
	}
	return waits, total
}

// TestLaw_RunTimeIsWhatWorkflowTakes: RunTime is how long Workflow itself
// takes at those durations, to the millisecond, on 60 random compositions
// and on the plan that showed the long pole isn't: (a ; b) ⊗ (c ; d) with
// a and d slow has a long pole of 11s and runs for 20s, since Workflow
// waits for a whole layer before the next.
func TestLaw_RunTimeIsWhatWorkflowTakes(t *testing.T) {
	sec := time.Second
	crossed := par(pipe(step("a", 10*sec), step("b", sec)), pipe(step("c", sec), step("d", 10*sec)))
	waits, total := runTime(t, crossed)
	_, pole := criticalPath(t, crossed)
	took := workflowTakes(t, crossed)
	if took != 20*sec || total != 20*sec || pole != 11*sec || !reflect.DeepEqual(waits, []plan.NodeID{"a", "d"}) {
		t.Fatalf("the workflow took %s; RunTime says %s waiting for %v, the long pole %s; want 20s, 20s for a and d, 11s", took, total, waits, pole)
	}
	r := rand.New(rand.NewSource(7))
	next := 0
	for i := 0; i < 60; i++ {
		x := randomTimed(r, 3, &next)
		_, total := runTime(t, x)
		if took := workflowTakes(t, x); took != total {
			t.Fatalf("the workflow took %s, RunTime says %s: %+v %v", took, total, x.p, x.d)
		}
	}
}

// TestLaw_RunTimeIsBounded: a run is never shorter than the plan's long
// pole and never longer than all its nodes together; it waits for one
// node of each layer, the slowest there, and its length is theirs added
// up. One after another adds: run(a ; b) = run(a) + run(b). Side by side
// is at least the longer and at most both: layers pair up, and each pair
// waits for its slower. On 300 random compositions.
func TestLaw_RunTimeIsBounded(t *testing.T) {
	r := rand.New(rand.NewSource(8))
	next := 0
	for i := 0; i < 300; i++ {
		a, b := randomTimed(r, 3, &next), randomTimed(r, 3, &next)
		for _, x := range []timed{a, pipe(a, b), par(a, b)} {
			waits, total := runTime(t, x)
			_, pole := criticalPath(t, x)
			var all, waited time.Duration
			for _, took := range x.d {
				all += took
			}
			layers, _ := x.p.Layers()
			if len(waits) != len(layers) {
				t.Fatalf("it waits for %v, but there are %d layers: %+v", waits, len(layers), x.p)
			}
			for i, id := range waits {
				for _, other := range layers[i] {
					if x.d[other] > x.d[id] || (x.d[other] == x.d[id] && other < id) {
						t.Fatalf("layer %d waits for %s (%s), but %s takes %s: %+v", i, id, x.d[id], other, x.d[other], x.p)
					}
				}
				waited += x.d[id]
			}
			if total != waited || total < pole || total > all {
				t.Fatalf("a run of %s, waiting %s in all; the long pole is %s and all nodes together %s: %+v %v", total, waited, pole, all, x.p, x.d)
			}
		}
		_, ra := runTime(t, a)
		_, rb := runTime(t, b)
		if _, got := runTime(t, pipe(a, b)); got != ra+rb {
			t.Fatalf("run(a ; b) = %s, want run(a) + run(b) = %s + %s", got, ra, rb)
		}
		if _, got := runTime(t, par(a, b)); got < max(ra, rb) || got > ra+rb {
			t.Fatalf("run(a ⊗ b) = %s, want between the longer of %s and %s and both", got, ra, rb)
		}
	}
}

// TestInv_RunTimeIsAFunctionOfTheGraph: RunTime depends only on the
// graph and the durations, never on the order nodes are listed in; of
// nodes equally slow in a layer it names the one whose ID sorts first. A
// node with no duration takes none, and a plan that isn't valid, a
// negative duration and durations too long to add up are errors, never a
// wrong length.
func TestInv_RunTimeIsAFunctionOfTheGraph(t *testing.T) {
	nodes := []plan.Node{
		{ID: "a", Activity: plan.EchoName}, {ID: "b", Activity: plan.EchoName}, {ID: "c", Activity: plan.EchoName},
		{ID: "x", Activity: plan.EchoName, Requires: []plan.NodeID{"a"}},
		{ID: "y", Activity: plan.EchoName, Requires: []plan.NodeID{"c"}},
	}
	d := map[plan.NodeID]time.Duration{"a": time.Second, "b": 3 * time.Second, "c": 3 * time.Second, "ghost": time.Hour}
	r := rand.New(rand.NewSource(3))
	for i := 0; i < 50; i++ {
		shuffled := append([]plan.Node{}, nodes...)
		r.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		waits, total, err := plan.Plan{Nodes: shuffled}.RunTime(d)
		// b and c tie at 3s; x and y at none.
		if err != nil || total != 3*time.Second || !reflect.DeepEqual(waits, []plan.NodeID{"b", "x"}) {
			t.Fatalf("order %v gave %v in %s (%v), want b then x in 3s", shuffled, waits, total, err)
		}
	}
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
		{"a negative duration", two, map[plan.NodeID]time.Duration{"b": -time.Nanosecond}, `node "b" has a negative duration`},
		// Side by side they'd fit a run; all together they don't, and that is the rule.
		{"too long to add up", plan.Plan{Nodes: nodes[:2]}, map[plan.NodeID]time.Duration{"a": longest, "b": time.Nanosecond}, "too long to add up"},
	} {
		waits, total, err := tc.p.RunTime(tc.d)
		if err == nil || !strings.Contains(err.Error(), tc.want) || waits != nil || total != 0 {
			t.Errorf("%s: %v in %s, error %v; want an error saying %q", tc.name, waits, total, err, tc.want)
		}
	}
	if _, total, err := two.RunTime(map[plan.NodeID]time.Duration{"a": longest - 1, "b": time.Nanosecond}); err != nil || total != longest {
		t.Errorf("the longest durations that fit: %s (%v)", total, err)
	}
}

// How long a run takes: fetch, then two steps side by side, then a
// report. Here it is the long pole's length; the second plan's isn't.
func ExamplePlan_RunTime() {
	p := plan.Plan{Nodes: []plan.Node{
		{ID: "fetch", Activity: "Fetch"},
		{ID: "resize", Activity: "Resize", Requires: []plan.NodeID{"fetch"}},
		{ID: "caption", Activity: "Caption", Requires: []plan.NodeID{"fetch"}},
		{ID: "report", Activity: "Report", Requires: []plan.NodeID{"resize", "caption"}},
	}}
	waits, total, err := p.RunTime(map[plan.NodeID]time.Duration{
		"fetch":   4 * time.Second,
		"resize":  2 * time.Second,
		"caption": 30 * time.Second,
		"report":  time.Second,
	})
	fmt.Println(waits, total, err)

	// Two pipelines side by side, one slow first and one slow last.
	q := plan.Plan{Nodes: []plan.Node{
		{ID: "a", Activity: "A"}, {ID: "b", Activity: "B", Requires: []plan.NodeID{"a"}},
		{ID: "c", Activity: "C"}, {ID: "d", Activity: "D", Requires: []plan.NodeID{"c"}},
	}}
	took := map[plan.NodeID]time.Duration{"a": 10 * time.Second, "b": time.Second, "c": time.Second, "d": 10 * time.Second}
	waits, total, _ = q.RunTime(took)
	_, pole, _ := q.CriticalPath(took)
	fmt.Println(waits, total, "long pole:", pole)
	// Output:
	// [fetch caption report] 35s <nil>
	// [a d] 20s long pole: 11s
}
