// Command run runs the scripts of the specification test suite in the directory
// that it is given, with the translated modules that the test compiles it with.
// It writes a line of JSON for each command that does not have the outcome that
// the script expects, and one with the number of commands that it ran.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"suite/host"
)

// An instance has what a module exports, by name: a function, the pointer to a
// global, a table or a memory as an importing instance takes it, or the bytes of a
// shared memory, which can grow to the capacity of the slice.
type instance map[string]func() any

// instantiate makes an instance of a translated module. link returns what the
// instance named module exports as name.
type instantiate func(link func(module, name string) any) map[string]func() any

// command is a command of a script.
type command struct {
	Type     string  `json:"type"`
	Line     int     `json:"line"`
	Name     string  `json:"name"`
	Filename string  `json:"filename"`
	Binary   string  `json:"binary_filename"`
	Module   string  `json:"module"`
	Instance string  `json:"instance"`
	As       string  `json:"as"`
	Text     string  `json:"text"`
	Action   action  `json:"action"`
	Expected []value `json:"expected"`
}

// action is a call of an exported function, or a read of an exported global.
type action struct {
	Type   string  `json:"type"`
	Module string  `json:"module"`
	Field  string  `json:"field"`
	Args   []value `json:"args"`
}

// value is an argument or a result: a number, with its bits as a decimal
// number, a vector, with a number for each lane, or a reference.
type value struct {
	Type     string          `json:"type"`
	LaneType string          `json:"lane_type"`
	Value    json.RawMessage `json:"value"`
	// Values are the possible results where there are several (Type "either").
	Values []value `json:"values"`
}

// outcome is what the command writes: a wrong outcome of the script's command at
// the line, or, without a script, the number of the commands that it ran.
type outcome struct {
	Script string
	Line   int
	Msg    string
	Ran    int
}

func main() {
	files, err := filepath.Glob(filepath.Join(os.Args[1], "*", "*", "*.json"))
	if err != nil {
		panic(err)
	}
	out := json.NewEncoder(os.Stdout)
	var total outcome
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			panic(err)
		}
		var s struct {
			Commands []command `json:"commands"`
		}
		if err := json.Unmarshal(data, &s); err != nil {
			panic(err)
		}
		name := filepath.Base(filepath.Dir(filepath.Dir(file))) + "/" + filepath.Base(filepath.Dir(file))
		fmt.Fprintln(os.Stderr, name) // tells which one ended the program
		r := &runner{
			script:     name,
			named:      map[string]instance{},
			defined:    map[string]string{},
			registered: map[string]instance{"spectest": spectest()},
		}
		for _, c := range s.Commands {
			err := r.run(c)
			if errors.Is(err, errNotRun) {
				continue
			}
			total.Ran++
			if err != nil {
				if err := out.Encode(outcome{Script: name, Line: c.Line, Msg: err.Error()}); err != nil {
					panic(err)
				}
			}
		}
	}
	if err := out.Encode(total); err != nil {
		panic(err)
	}
}

// spectest returns the instance that the scripts import from as "spectest".
func spectest() instance {
	i32, i64, f32, f64 := int32(666), int64(666), float32(666.6), 666.6
	type table = struct {
		Elems []any
		Max   uint32
	}
	exports := instance{}
	for name, v := range map[string]any{
		"global_i32":    &i32,
		"global_i64":    &i64,
		"global_f32":    &f32,
		"global_f64":    &f64,
		"table":         &table{make([]any, 10), 20},
		"table64":       &table{make([]any, 10), 20},
		"memory":        host.Instantiate(nil)["memory"](),
		"shared_memory": make([]byte, 1<<16, 2<<16),
		"print":         func() {},
		"print_i32":     func(int32) {},
		"print_i64":     func(int64) {},
		"print_f32":     func(float32) {},
		"print_f64":     func(float64) {},
		"print_i32_f32": func(int32, float32) {},
		"print_f64_f64": func(float64, float64) {},
	} {
		exports[name] = func() any { return v }
	}
	return exports
}

// errNotRun is the error of a command of a kind that is left out, and of one that
// needs an instance that is not there: its module is not translated, or making it
// had an outcome of its own.
var errNotRun = errors.New("not run")

// trap is what a translated module panicked with.
type trap struct{ value any }

func (t trap) Error() string { return fmt.Sprint(t.value) }

// catch sets err to the panic of the function that defers it.
func catch(err *error) {
	switch p := recover(); p {
	case nil:
	case errNotRun:
		*err = errNotRun
	default:
		*err = trap{p}
	}
}

// runner runs a script.
type runner struct {
	script     string
	current    instance
	named      map[string]instance
	defined    map[string]string // the files of the modules that are only defined, by name
	registered map[string]instance
}

func (r *runner) instantiate(file string) (inst instance, err error) {
	module, ok := modules[r.script+"/"+file]
	if !ok {
		return nil, errNotRun
	}
	defer catch(&err)
	return module(func(module, name string) any {
		from, ok := r.registered[module]
		if ok && from == nil {
			panic(errNotRun)
		}
		if from[name] == nil {
			panic(fmt.Sprintf("nothing is registered as %q %q", module, name))
		}
		return from[name]()
	}), nil
}

func (r *runner) instance(name string) instance {
	if name == "" {
		return r.current
	}
	return r.named[name]
}

// act returns the results of the action.
func (r *runner) act(a action) (results []any, err error) {
	inst := r.instance(a.Module)
	if inst == nil {
		return nil, errNotRun
	}
	defer catch(&err)
	export := reflect.ValueOf(inst[a.Field]())
	if a.Type == "get" {
		return []any{export.Elem().Interface()}, nil
	}
	args := make([]reflect.Value, len(a.Args))
	for i, v := range a.Args {
		args[i] = v.argument()
	}
	for _, res := range export.Call(args) {
		results = append(results, res.Interface())
	}
	return results, nil
}

// run runs a command and returns how its outcome is not the expected one.
func (r *runner) run(c command) error {
	file := c.Filename
	if c.Binary != "" {
		file = c.Binary
	}
	switch c.Type {
	case "module", "module_instance":
		name := c.Name
		if c.Type == "module_instance" {
			file, name = r.defined[c.Module], c.Instance
		}
		var err error
		r.current, err = r.instantiate(file)
		if name != "" {
			r.named[name] = r.current
		}
		return err
	case "module_definition":
		r.defined[c.Name] = file
	case "register":
		r.registered[c.As] = r.instance(c.Name)
	case "action":
		_, err := r.act(c.Action)
		return err
	case "assert_return":
		results, err := r.act(c.Action)
		if err != nil {
			return err
		}
		if len(results) != len(c.Expected) {
			return fmt.Errorf("%d results, not %d", len(results), len(c.Expected))
		}
		for i, want := range c.Expected {
			if !want.matches(results[i]) {
				if typ, bits := resultBits(results[i]); typ != "" {
					return fmt.Errorf("result %d is %s %#x, not %s %s", i, typ, bits, want.Type, want.Value)
				}
				return fmt.Errorf("result %d is %v, not %s %s", i, results[i], want.Type, want.Value)
			}
		}
	case "assert_exception":
		_, err := r.act(c.Action)
		return trapsWith(err, "uncaught exception")
	case "assert_trap":
		_, err := r.act(c.Action)
		return trapsWith(err, c.Text)
	case "assert_uninstantiable":
		_, err := r.instantiate(file)
		return trapsWith(err, c.Text)
	case "assert_exhaustion", "assert_unlinkable", "assert_invalid", "assert_malformed", "assert_invalid_custom",
		"assert_malformed_custom":
		// An exhausted stack ends a Go program, the types of Go tell less
		// than those of WebAssembly, and the others have no instance: TestModules
		// has those with a binary module.
		return errNotRun
	default:
		return fmt.Errorf("unknown command %q", c.Type)
	}
	return nil
}

// trapTexts has, by what the scripts call a trap, what a translated module says
// that uses other texts. Most are errors of the Go runtime, which has no other
// way to tell them apart. Assembly has a text of its own for an indirect call
// with an index past the table, and one for an element that is null or has
// another type.
var trapTexts = map[string][]string{
	"out of bounds memory access": {"wasm: memory access out of bounds"},
	"out of bounds table access":  {"wasm: table access out of bounds", "index out of range"},
	"undefined element":           {"index out of range", "wasm: out of bounds access"},
	"uninitialized element":       {"interface {} is nil", "wasm: indirect call type mismatch"},
	"uninitialized element 2":     {"interface {} is nil", "wasm: indirect call type mismatch"},
	"indirect call type mismatch": {"interface {} is func("},
}

// trapsWith returns how err is not the trap that the scripts call want.
func trapsWith(err error, want string) error {
	if errors.Is(err, errNotRun) {
		return err
	}
	if err == nil {
		return errors.New("no trap")
	}
	got := err.Error()
	if !slices.ContainsFunc(append(trapTexts[want], want), func(text string) bool { return strings.Contains(got, text) }) {
		return fmt.Errorf("the trap %q, not %q", got, want)
	}
	return nil
}

// lanes returns the type and the numbers of the lanes of a vector. A number is
// a vector of one lane here.
func (v value) lanes() (typ string, numbers []string) {
	if v.Type != "v128" {
		return v.Type, []string{v.str()}
	}
	if err := json.Unmarshal(v.Value, &numbers); err != nil {
		panic(err)
	}
	return v.LaneType, numbers
}

// str returns the value of a number or a reference.
func (v value) str() (s string) {
	if err := json.Unmarshal(v.Value, &s); err != nil {
		panic(err)
	}
	return s
}

var laneBits = map[string]int{"i8": 8, "i16": 16, "i32": 32, "i64": 64, "f32": 32, "f64": 64}

// parseBits returns the bits of a number, which can be signed.
func parseBits(s string, bits int) uint64 {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return uint64(n) << (64 - bits) >> (64 - bits)
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		panic(err)
	}
	return n
}

// reference is a reference of the host.
type reference string

// argument returns v as an exported function takes it.
func (v value) argument() reflect.Value {
	if laneBits[v.Type] == 0 && v.Type != "v128" {
		var ref any
		if s := v.str(); s != "null" {
			ref = reference(s)
		}
		return reflect.ValueOf(&ref).Elem()
	}
	typ, numbers := v.lanes()
	var bits [2]uint64
	for i, n := range numbers {
		at := i * laneBits[typ]
		bits[at/64] |= parseBits(n, laneBits[typ]) << (at % 64)
	}
	switch v.Type {
	case "i32":
		return reflect.ValueOf(int32(bits[0]))
	case "i64":
		return reflect.ValueOf(int64(bits[0]))
	case "f32":
		return reflect.ValueOf(math.Float32frombits(uint32(bits[0])))
	case "f64":
		return reflect.ValueOf(math.Float64frombits(bits[0]))
	}
	return reflect.ValueOf(bits)
}

// matches reports whether got, a result, is the expected v.
func (v value) matches(got any) bool {
	if v.Type == "either" {
		return slices.ContainsFunc(v.Values, func(v value) bool { return v.matches(got) })
	}
	typ, bits := resultBits(got)
	if typ == "" {
		return v.matchesRef(got)
	}
	if typ != v.Type {
		return false
	}
	lane, numbers := v.lanes()
	size := laneBits[lane]
	for i, want := range numbers {
		if !laneMatches(want, bits[i*size/64]>>(i*size%64)<<(64-size)>>(64-size), size) {
			return false
		}
	}
	return true
}

// resultBits returns the type and the bits of a result, or "" for a reference.
func resultBits(got any) (typ string, bits [2]uint64) {
	switch got := got.(type) {
	case int32:
		return "i32", [2]uint64{uint64(uint32(got))}
	case int64:
		return "i64", [2]uint64{uint64(got)}
	case float32:
		return "f32", [2]uint64{uint64(math.Float32bits(got))}
	case float64:
		return "f64", [2]uint64{math.Float64bits(got)}
	case [2]uint64:
		return "v128", got
	}
	return "", bits
}

func laneMatches(want string, got uint64, bits int) bool {
	quiet, sign := uint64(0x7fc00000), uint64(1)<<31
	if bits == 64 {
		quiet, sign = 0x7ff8000000000000, 1<<63
	}
	switch want {
	case "nan:canonical":
		return got&^sign == quiet
	case "nan:arithmetic":
		return got&quiet == quiet
	}
	return got == parseBits(want, bits)
}

// matchesRef reports whether got is the expected reference: without a value, v
// stands for any of its type, and the types of null have null only.
func (v value) matchesRef(got any) bool {
	switch v.Type {
	case "externref", "funcref":
		if v.Value == nil {
			return got != nil
		}
		if s := v.str(); s != "null" {
			return got == reference(s)
		}
		return got == nil
	case "exnref", "refnull", "nullref", "nullfuncref", "nullexternref", "nullexnref":
		return got == nil
	}
	return false
}
