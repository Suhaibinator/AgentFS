package safejq

import (
	"context"
	"fmt"
	"math/big"
	"time"
)

// meter is the context gojq runs with. gojq calls Done once per virtual
// machine instruction when its context is not context.Background, so Done
// doubles as the instruction counter. Exceeding a budget closes the channel
// Done returns and makes Err report the limit. gojq calls Done only from the
// goroutine running the query, so the counters need no synchronization.
type meter struct {
	parent   context.Context
	limits   Limits
	steps    int64
	work     int64
	memory   int64
	exceeded error
}

var closedChannel = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

func (m *meter) Deadline() (time.Time, bool) { return m.parent.Deadline() }
func (m *meter) Value(key any) any           { return m.parent.Value(key) }

func (m *meter) Done() <-chan struct{} {
	if m.exceeded != nil {
		return closedChannel
	}
	m.steps++
	m.memory += stepMemory
	switch {
	case m.steps > m.limits.MaxSteps:
		m.exceeded = &LimitError{Kind: "steps", Limit: m.limits.MaxSteps}
	case m.memory > m.limits.MaxMemory:
		m.exceeded = &LimitError{Kind: "memory", Limit: m.limits.MaxMemory}
	default:
		return m.parent.Done()
	}
	return closedChannel
}

func (m *meter) Err() error {
	if m.exceeded != nil {
		return m.exceeded
	}
	return m.parent.Err()
}

// stepMemory approximates what one instruction can allocate on the gojq
// stack and in arrays it appends to.
const stepMemory = 64

// LimitError reports an exceeded evaluation budget.
type LimitError struct {
	Kind  string // steps, work, memory, value, depth, output or time
	Limit int64
}

func (e *LimitError) Error() string {
	switch e.Kind {
	case "steps":
		return fmt.Sprintf("jq expression exceeded the limit of %d evaluation steps", e.Limit)
	case "work":
		return fmt.Sprintf("jq expression exceeded the limit of %d units of work", e.Limit)
	case "memory":
		return fmt.Sprintf("jq expression exceeded the memory limit of %d bytes", e.Limit)
	case "value":
		return fmt.Sprintf("jq expression produced a value larger than the limit of %d bytes", e.Limit)
	case "depth":
		return fmt.Sprintf("jq expression produced a value nested deeper than %d levels", e.Limit)
	case "output":
		return fmt.Sprintf("jq output exceeded the limit of %d bytes", e.Limit)
	default:
		return fmt.Sprintf("jq expression exceeded its %s limit", e.Kind)
	}
}

func (m *meter) fail(err *LimitError) error {
	if m.exceeded == nil {
		m.exceeded = err
	}
	return m.exceeded
}

func (m *meter) chargeWork(units int64) error {
	m.work += units
	if m.work > m.limits.MaxWork {
		return m.fail(&LimitError{Kind: "work", Limit: m.limits.MaxWork})
	}
	return nil
}

func (m *meter) chargeMemory(bytes int64) error {
	m.memory += bytes
	if m.memory > m.limits.MaxMemory {
		return m.fail(&LimitError{Kind: "memory", Limit: m.limits.MaxMemory})
	}
	return nil
}

// size describes a value as a tree, counting shared subtrees each time they
// occur, which is the cost of encoding or traversing it.
type size struct {
	bytes   int64 // approximate expanded size in bytes
	strings int64 // bytes of string data, including object keys
	nodes   int64
}

// Approximate per-node costs in bytes.
const (
	nodeBytes  = 16
	entryBytes = 32
	// bigIntWeight makes large integers expensive: arithmetic and decimal
	// conversion are superlinear in their length.
	bigIntWeight = 256
)

// measure walks v, stopping as soon as it exceeds the per-value limit or
// the depth limit. The walk is charged as work, so it is bounded both per
// call and in total.
func (m *meter) measure(v any) (size, error) {
	var s size
	var walk func(v any, depth int) error
	walk = func(v any, depth int) error {
		if depth > m.limits.MaxDepth {
			return m.fail(&LimitError{Kind: "depth", Limit: int64(m.limits.MaxDepth)})
		}
		s.nodes++
		switch v := v.(type) {
		case string:
			s.bytes += nodeBytes + int64(len(v))
			s.strings += int64(len(v))
		case *big.Int:
			s.bytes += nodeBytes + int64(v.BitLen()/8+1)*bigIntWeight
		case []any:
			s.bytes += nodeBytes + int64(len(v))*nodeBytes
			for _, item := range v {
				if s.bytes > m.limits.MaxValue {
					break
				}
				if err := walk(item, depth+1); err != nil {
					return err
				}
			}
		case map[string]any:
			s.bytes += nodeBytes
			for key, item := range v {
				if s.bytes > m.limits.MaxValue {
					break
				}
				s.bytes += entryBytes + int64(len(key))
				s.strings += int64(len(key))
				if err := walk(item, depth+1); err != nil {
					return err
				}
			}
		default:
			s.bytes += nodeBytes
		}
		if s.bytes > m.limits.MaxValue {
			return m.fail(&LimitError{Kind: "value", Limit: m.limits.MaxValue})
		}
		return nil
	}
	err := walk(v, 0)
	if chargeErr := m.chargeWork(s.nodes + s.strings/64); err == nil {
		err = chargeErr
	}
	return s, err
}
