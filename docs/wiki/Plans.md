## Data model

```go
type Plan struct {
    Nodes    []Node  `json:"nodes"`
    Defaults Options `json:"defaults,omitzero"`
}

type Node struct {
    ID       NodeID   `json:"id"`        // unique within the plan
    Activity string   `json:"activity"`  // registered Temporal activity name
    Args     []string `json:"args,omitempty"`
    Requires []NodeID `json:"requires,omitempty"` // upstream nodes this one consumes
    Options  Options  `json:"options,omitzero"`
}
```

A plan is plain data, not Go closures. Temporal dispatches activities by registered name and records serializable arguments, and replay requires every activity to be registered in advance. So the graph has to be data. Anything that can produce JSON can produce a plan: a DSL translator, a build description, or an LLM (as long as the result is validated).

## Validation

`Submit` calls `Validate` and refuses to start an invalid plan. `Workflow` validates again, failing with the non-retryable error type `InvalidPlan`, so a plan started some other way is caught too. A plan is invalid if:

- it has no nodes
- a node has an empty `ID`, a duplicate `ID`, or an empty `Activity`
- a node `Requires` an unknown node, or itself
- the graph has a cycle
- any `Timeout`, `Heartbeat` or `MaxAttempts` is negative

`Validate` doesn't check that activities are registered. An unregistered name fails when that node is dispatched.

## Execution

[[/images/layers.svg|alt=Layer 0 runs side by side, a barrier, then layer 1]]


1. `Layers` sorts the nodes into topological layers. Layer 0 is every node with no `Requires`; layer *k* is every node whose dependencies are all in earlier layers. IDs within a layer are sorted, and nodes are always walked in plan order (never a map), so scheduling is deterministic. Temporal's `workflowcheck` analyzer verifies this on every push.
2. All nodes in a layer are dispatched in parallel. The next layer starts only after **every** node in the current layer finishes. `TestInv_LayerRunsInParallel` checks this: three nodes each wait until all three have started, so the plan fails if they run one at a time.
3. Each node receives a `plan.Input`:

   ```go
   type Input struct {
       NodeID   string            `json:"node_id"`
       Args     []string          `json:"args,omitempty"`
       Upstream map[string]string `json:"upstream,omitempty"` // upstream node ID -> its output
   }
   ```

   and returns a `string`. `Upstream` is a map, so it has no order. A node that joins several branches tells them apart by node ID, and any order it imposes is its own choice.
4. The first node failure, after its retries are used up, fails the workflow.
5. `Workflow` returns:

   ```go
   type Result struct {
       Outputs    map[string]string // every node's output
       Leaves     []string          // nodes nothing depends on, sorted
       DurationMs int64
   }
   ```

## The long pole

[[/images/long-pole.svg|alt=The plan fetch ; (resize ⊗ caption) ; report with a duration on each node; the long pole is fetch, caption, report, 35 s, and resize is off it]]

`Plan.CriticalPath` answers "how long does this plan take, and which nodes decide that?" Give it how long each node takes, and it returns the plan's **long pole** (its critical path): the chain of nodes, each requiring the one before it, that takes longest from start to end, and how long that is.

```go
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
```

(`ExamplePlan_CriticalPath` runs this on every push.) It is a pure function: no Temporal, no clock, no I/O. It walks the layers `Layers` gives, once: a node ends its own duration after the last of the nodes it requires, all of which are in earlier layers, so each node is looked at once and each `Requires` edge once. Where the durations come from is the caller's business: measured times, medians of earlier runs (as [loom](https://github.com/heedle-ai/loom/wiki/How-It-Works#know-before-you-run) does), or each node's `Timeout`.

- A node the durations don't name takes no time. A duration for a node the plan doesn't have is ignored.
- Of two chains equally long, it follows the node whose ID sorts first, so the answer depends only on the graph and the durations, never on the order nodes or their `Requires` are listed in (`TestInv_CriticalPathIsAFunctionOfTheGraph`); of chains that end at different leaves, the one whose leaf sorts first (`TestInv_CriticalPathOfEqualLeavesFollowsTheFirst`).
- A plan that isn't valid, a negative duration, or durations too long to add up in a `time.Duration` are errors, never a wrong length (`TestInv_CriticalPathRefusesWhatItCantAdd`).

Its laws, which sit beside [weft's](https://github.com/heedle-ai/weft/wiki/Laws) (`;` adds, `⊗` takes the longest):

| Law | Statement | Test |
|---|---|---|
| Bounds | The long pole is at least the longest single node and at most all nodes together, and it is a real chain of the plan whose durations add up to its length | `TestLaw_CriticalPathIsBounded` (300 random compositions) |
| Pipe | `long(a ; b) = long(a) + long(b)`: for nodes one after another, the sum of them all | `TestLaw_CriticalPathOfAPipeIsTheSum` (300 random compositions) |
| Par | `long(a ⊗ b) = max(long(a), long(b))`: for nodes side by side, the longest of them | `TestLaw_CriticalPathOfAParIsTheLongest` (300 random compositions) |
| Every chain | On small plans it equals the longest of every chain, each one walked | `FuzzCriticalPath` |

The long pole is the least a run can take at those durations. `Workflow` can take longer, because [layers are barriers](#limits-to-design-around): a node waits for the whole layer before its own, including nodes it doesn't require.

## How long a run takes

`Plan.RunTime` answers "how long does `Workflow` take to run this plan?" for the same durations. `Workflow` runs a plan layer by layer and waits for a whole layer before starting the next, so a run takes each layer's slowest node, one layer after another: `RunTime` returns the sum, over the layers, of the longest duration in each, and the node each layer waits for.

```go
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
```

(`ExamplePlan_RunTime` runs this on every push.) For the first plan the run is as long as its long pole. For the second it is nearly twice as long: `b` requires only `a`, but waits for `c` too, and `d` waits for `a`. Use `RunTime` to say how long a run takes, and `CriticalPath` to say which chain of dependencies is the least it could take.

- The rules for the durations are `CriticalPath`'s: a node they don't name takes no time, and a plan that isn't valid, a negative duration or durations too long to add up are errors.
- Of nodes equally slow in a layer it names the one whose ID sorts first, so the answer depends only on the graph and the durations (`TestInv_RunTimeIsAFunctionOfTheGraph`).
- It counts the nodes' own time. Temporal's time between one layer and the next, usually milliseconds, isn't in it.

| Law | Statement | Test |
|---|---|---|
| The workflow | `RunTime` is how long `Workflow` itself takes at those durations, to the millisecond, run in Temporal's test environment on its clock | `TestLaw_RunTimeIsWhatWorkflowTakes` (60 random compositions) |
| Bounds | A run is at least the long pole and at most all nodes together, and waits for the slowest node of each layer | `TestLaw_RunTimeIsBounded` (300 random compositions) |
| Pipe | `run(a ; b) = run(a) + run(b)` | `TestLaw_RunTimeIsBounded` |
| Par | `max(run(a), run(b)) ≤ run(a ⊗ b) ≤ run(a) + run(b)`: layers pair up, and each pair waits for its slower | `TestLaw_RunTimeIsBounded` |

## Options

Options resolve in three levels, the later overriding the earlier field by field:
`plan.DefaultOptions`, then `Plan.Defaults`, then `Node.Options`. `OptionsFor(node)` gives the result.

| Field | Temporal setting | Default |
|---|---|---|
| `TaskQueue` | Activity task queue, to send a node to specific workers (a GPU host, a build box) | The workflow's own queue |
| `Timeout` | `StartToCloseTimeout`, per attempt | 3 minutes |
| `Heartbeat` | `HeartbeatTimeout` | none |
| `MaxAttempts` | `RetryPolicy.MaximumAttempts`, including the first | 3 |
| `NonRetryable` | `RetryPolicy.NonRetryableErrorTypes` | `InvalidInput`, `InvalidPlan`, `ConfigurationError` |

`NonRetryable` is the exception to overriding: each level **adds** to the list, so an error type marked never-worth-retrying stays that way. Retries back off from 1 second, doubling each time.

## Idempotent submission

Give the workflow ID a value derived from the work itself, and the same work runs only once:

```go
run, err := plan.Submit(ctx, c, p, client.StartWorkflowOptions{
    ID:                       requestHash, // e.g. a hash of the plan and its inputs
    TaskQueue:                "build",
    WorkflowIDConflictPolicy: enums.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
})
```

Once warp exists, this hash will be the plan's content hash plus the hash of its input tree.

## Limits to design around

- **Outputs must stay small.** Every `Input` and output is stored in Temporal's workflow history, which has size limits. A node that produces something large should store it elsewhere (warp, once built) and return a reference.
- **Layers are barriers.** A slow node holds back every node in later layers, even ones that don't depend on it. So a run can take longer than the plan's [long pole](#the-long-pole), which counts only the waits `Requires` asks for. [`RunTime`](#how-long-a-run-takes) is how long it does take.
- **One output type.** Nodes exchange strings. Use JSON or a content hash for structured data.
- **Side effects aren't undone.** A failed plan doesn't roll back what earlier nodes did. Make activities idempotent, especially with `MaxAttempts > 1`.
