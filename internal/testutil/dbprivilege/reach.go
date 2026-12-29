package dbprivilege

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// Program is the SSA form of the module's packages a process is built from.
type Program struct {
	prog     *ssa.Program
	packages map[string]*ssa.Package
	// concrete are the module's non-generic types and their pointers: what a
	// call of an interface method may reach.
	concrete []types.Type
	module   string
}

// Root is a function a process starts from: the function Name of the package,
// or the method Name of its type Type. Package is the path below the module.
type Root struct {
	Package string
	Type    string
	Name    string
}

// Statement is one SQL statement a process can reach, with the function that
// runs it.
type Statement struct {
	SQL  string
	Func string
}

// Copy is one table a process copies rows into.
type Copy struct {
	Table string
	Func  string
}

// Start is one workflow a process can start.
type Start struct {
	Workflow string
	Func     string
}

// Reach is what a process can do in the database.
type Reach struct {
	// Starts are the workflows the process can start through
	// usecase.Workflows, and UnknownStarts the calls whose workflow name
	// cannot be worked out.
	Starts        []Start
	UnknownStarts []string
	Statements    []Statement
	Copies        []Copy
	// Unknown names the calls whose statement cannot be worked out.
	Unknown []string
}

// Load builds the SSA form of the packages matched by patterns, run in dir.
func Load(dir string, patterns ...string) (*Program, error) {
	cfg := &packages.Config{Mode: packages.LoadSyntax | packages.NeedModule, Dir: dir}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, err
	}
	p := &Program{packages: map[string]*ssa.Package{}}
	for _, pkg := range pkgs {
		if len(pkg.Errors) > 0 {
			return nil, fmt.Errorf("load %s: %v", pkg.PkgPath, pkg.Errors[0])
		}
		if pkg.Module != nil {
			p.module = pkg.Module.Path + "/"
		}
	}
	prog, built := ssautil.Packages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	p.prog = prog
	for _, pkg := range built {
		if pkg == nil || isMockPackage(pkg.Pkg.Path()) {
			continue
		}
		p.packages[strings.TrimPrefix(pkg.Pkg.Path(), p.module)] = pkg
		for _, m := range pkg.Members {
			t, ok := m.(*ssa.Type)
			if !ok {
				continue
			}
			if n, ok := t.Type().(*types.Named); ok && n.TypeParams().Len() == 0 && !types.IsInterface(n) {
				p.concrete = append(p.concrete, n, types.NewPointer(n))
			}
		}
	}
	return p, nil
}

func isMockPackage(path string) bool {
	return strings.HasSuffix(path, "/mocks") || strings.Contains(path, "/mocks/")
}

// Packages returns the paths below the module of the loaded packages.
func (p *Program) Packages() []string {
	paths := make([]string, 0, len(p.packages))
	for path := range p.packages {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

func (p *Program) function(r Root) (*ssa.Function, error) {
	pkg := p.packages[r.Package]
	if pkg == nil {
		return nil, fmt.Errorf("no package %q is loaded", r.Package)
	}
	var f *ssa.Function
	if r.Type == "" {
		f = pkg.Func(r.Name)
	} else if t := pkg.Type(r.Type); t != nil {
		f = p.prog.LookupMethod(types.NewPointer(t.Type()), pkg.Pkg, r.Name)
	}
	if f == nil {
		return nil, fmt.Errorf("no function %s.%s.%s", r.Package, r.Type, r.Name)
	}
	return f, nil
}

// walk is one traversal of the calls of a process.
type walk struct {
	p    *Program
	seen map[*ssa.Function]bool
	// calls are the call sites of each reached function.
	calls map[*ssa.Function][]*ssa.CallCommon
	// closures are the places each reached closure is made.
	closures map[*ssa.Function][]*ssa.MakeClosure
	// fields are the values stored in struct fields, read on first use.
	fields map[*ssa.FieldAddr][]ssa.Value
	queue  []*ssa.Function
}

func (w *walk) add(f *ssa.Function) {
	if f == nil || w.seen[f] {
		return
	}
	w.seen[f] = true
	w.queue = append(w.queue, f)
}

// Reach follows the calls from roots and returns the statements they can run.
// A call of an interface method reaches every type of the module that
// implements it, so Reach may name more than the process runs, never less,
// except for calls through reflection.
func (p *Program) Reach(roots ...Root) (Reach, error) {
	w := &walk{
		p:        p,
		seen:     map[*ssa.Function]bool{},
		calls:    map[*ssa.Function][]*ssa.CallCommon{},
		closures: map[*ssa.Function][]*ssa.MakeClosure{},
	}
	for _, r := range roots {
		f, err := p.function(r)
		if err != nil {
			return Reach{}, err
		}
		w.add(f)
	}
	for len(w.queue) > 0 {
		f := w.queue[0]
		w.queue = w.queue[1:]
		w.visit(f)
	}
	return w.collect(), nil
}

func (w *walk) visit(f *ssa.Function) {
	for _, block := range f.Blocks {
		for _, instr := range block.Instrs {
			w.addValues(instr)
			switch in := instr.(type) {
			case *ssa.MakeClosure:
				if fn, ok := in.Fn.(*ssa.Function); ok {
					w.closures[fn] = append(w.closures[fn], in)
				}
			case *ssa.MakeInterface:
				w.addExternalMethods(in)
			case ssa.CallInstruction:
				w.addCallees(in.Common())
			}
		}
	}
}

// addValues reaches the functions instr uses as values.
func (w *walk) addValues(instr ssa.Instruction) {
	var operands []*ssa.Value
	for _, op := range instr.Operands(operands) {
		if op == nil || *op == nil {
			continue
		}
		if fn, ok := (*op).(*ssa.Function); ok {
			w.add(fn)
		}
	}
}

// addExternalMethods reaches the methods a value offers to code outside the
// module through an interface of that code, such as a generated RPC handler
// interface: the calls of it are not in the module.
func (w *walk) addExternalMethods(in *ssa.MakeInterface) {
	named, ok := types.Unalias(in.Type()).(*types.Named)
	if !ok || w.ours(named.Obj().Pkg()) {
		return
	}
	iface, ok := named.Underlying().(*types.Interface)
	if !ok {
		return
	}
	for method := range iface.Methods() {
		w.add(w.p.prog.LookupMethod(in.X.Type(), method.Pkg(), method.Name()))
	}
}

func (w *walk) ours(pkg *types.Package) bool {
	return pkg != nil && strings.HasPrefix(pkg.Path(), w.p.module)
}

func (w *walk) addCallees(call *ssa.CallCommon) {
	if !call.IsInvoke() {
		if f := call.StaticCallee(); f != nil {
			w.calls[f] = append(w.calls[f], call)
			w.add(f)
		}
		return
	}
	iface, ok := call.Value.Type().Underlying().(*types.Interface)
	if !ok {
		return
	}
	for _, t := range w.p.concrete {
		if !types.Implements(t, iface) {
			continue
		}
		if f := w.p.prog.LookupMethod(t, call.Method.Pkg(), call.Method.Name()); f != nil {
			w.calls[f] = append(w.calls[f], call)
			w.add(f)
		}
	}
}

// collector gathers the statements of the database calls of a walk, each once.
type collector struct {
	w     *walk
	seen  map[string]bool
	reach Reach
}

// collect reads the statements of every database call of the reached
// functions.
func (w *walk) collect() Reach {
	funcs := make([]*ssa.Function, 0, len(w.seen))
	for f := range w.seen {
		if !isDatabaseWrapper(f) && !isWorkflowStarter(f) {
			funcs = append(funcs, f)
		}
	}
	slices.SortFunc(funcs, func(a, b *ssa.Function) int { return strings.Compare(a.String(), b.String()) })

	c := &collector{w: w, seen: map[string]bool{}}
	for _, f := range funcs {
		name := w.shortName(f)
		for _, block := range f.Blocks {
			for _, instr := range block.Instrs {
				if call, ok := instr.(ssa.CallInstruction); ok {
					c.call(name, isForwarder(f), call.Common())
				}
			}
		}
	}
	return c.reach
}

// isForwarder reports whether f is a method the compiler made to forward a
// call, such as a promoted method of an embedded field. An instance of a
// generic method, which the compiler makes too, has a body of its own.
func isForwarder(f *ssa.Function) bool {
	return f.Signature.Recv() != nil && strings.HasPrefix(f.Synthetic, "wrapper for ")
}

// call records what the call of the function name hands to pgx, if anything.
func (c *collector) call(name string, forwarder bool, call *ssa.CallCommon) {
	// A method the compiler made to forward a call, such as a promoted method
	// of an embedded pgx.Tx, has nothing of its own: what its caller hands it
	// is read where the caller calls it.
	if forwarder {
		return
	}
	if arg, ok := startCall(call); ok {
		c.start(name, arg)
		return
	}
	kind, arg, ok := databaseCall(call)
	if !ok {
		return
	}
	if kind == copyCall {
		table, ok := copyTarget(arg)
		if !ok {
			c.unknown(name + ": the table of a CopyFrom is not written out where it is called")
			return
		}
		if c.first("copy " + table) {
			c.reach.Copies = append(c.reach.Copies, Copy{Table: table, Func: name})
		}
		return
	}
	texts, ok := c.w.text(arg, nil, map[ssa.Value]bool{})
	if !ok {
		c.unknown(name + ": the text of a statement cannot be worked out")
		return
	}
	for _, sql := range texts {
		if c.first("statement " + sql) {
			c.reach.Statements = append(c.reach.Statements, Statement{SQL: sql, Func: name})
		}
	}
}

// start records the workflows the call of the function name can start.
func (c *collector) start(name string, arg ssa.Value) {
	workflows, ok := c.w.text(arg, nil, map[ssa.Value]bool{})
	if !ok {
		message := name + ": the name of a workflow cannot be worked out"
		if c.first("unknown start " + message) {
			c.reach.UnknownStarts = append(c.reach.UnknownStarts, message)
		}
		return
	}
	for _, workflow := range workflows {
		if c.first("start " + workflow) {
			c.reach.Starts = append(c.reach.Starts, Start{Workflow: workflow, Func: name})
		}
	}
}

// startCall reports whether call starts a workflow, and returns the argument
// that names it. It is told by the shape of usecase.Workflows.Start, so a call
// through any interface of the module with that method counts as well.
func startCall(call *ssa.CallCommon) (ssa.Value, bool) {
	name, sig, args, ok := methodCall(call)
	if !ok || name != "Start" || !sig.Variadic() || sig.Params().Len() != 5 {
		return nil, false
	}
	if !strings.HasSuffix(sig.Params().At(4).Type().String(), "/internal/usecase.StartOption") {
		return nil, false
	}
	return args[1], true
}

func (c *collector) unknown(message string) {
	if c.first("unknown " + message) {
		c.reach.Unknown = append(c.reach.Unknown, message)
	}
}

// first reports whether key is seen for the first time.
func (c *collector) first(key string) bool {
	if c.seen[key] {
		return false
	}
	c.seen[key] = true
	return true
}

// shortName is the name of f without the module's path.
func (w *walk) shortName(f *ssa.Function) string {
	return strings.ReplaceAll(f.String(), w.p.module, "")
}

// isDatabaseWrapper reports whether f is a method of the traced wrappers of
// pgx, which pass on the statement of their caller.
func isDatabaseWrapper(f *ssa.Function) bool {
	recv := f.Signature.Recv()
	if recv == nil {
		return false
	}
	t := recv.Type()
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := t.(*types.Named)
	return ok && strings.HasPrefix(named.Obj().Name(), "Traced")
}

type callKind int

const (
	queryCall callKind = iota
	copyCall
)

// isWorkflowStarter reports whether f is the method that starts a workflow
// through its database function. The text of its statement holds the name of
// the workflow, which [Reach.Starts] reads where the workflow is started.
func isWorkflowStarter(f *ssa.Function) bool {
	return f.String() == "(*"+workflowClient+").Start"
}

// workflowClient is the type, below the module, that starts workflows outside
// the worker.
const workflowClient = "github.com/liverty-music/backend/internal/infrastructure/workflow.ProcessClient"

// databaseCall reports whether call hands a statement to pgx, and returns the
// argument that names it: the SQL text of Exec, Query, QueryRow, Queue and
// Prepare, or the table of CopyFrom. The methods are told by their pgx types,
// so a call through an interface of the module counts as well.
func databaseCall(call *ssa.CallCommon) (callKind, ssa.Value, bool) {
	name, sig, args, ok := methodCall(call)
	if !ok {
		return 0, nil, false
	}
	method, ok := databaseMethods[name]
	if !ok || !method.matches(sig) {
		return 0, nil, false
	}
	return method.kind, args[method.argument], true
}

// methodCall returns the name, signature and arguments, without the receiver,
// of a call of a method.
func methodCall(call *ssa.CallCommon) (string, *types.Signature, []ssa.Value, bool) {
	if call.IsInvoke() {
		return call.Method.Name(), call.Method.Signature(), call.Args, true
	}
	f := call.StaticCallee()
	if f == nil || f.Signature.Recv() == nil {
		return "", nil, nil, false
	}
	return f.Name(), f.Signature, call.Args[1:], true
}

const (
	pgxRows       = "github.com/jackc/pgx/v5.Rows"
	pgxRow        = "github.com/jackc/pgx/v5.Row"
	pgxIdentifier = "github.com/jackc/pgx/v5.Identifier"
	commandTag    = "github.com/jackc/pgx/v5/pgconn.CommandTag"
)

// databaseMethod is the shape of a method of pgx that names a statement.
type databaseMethod struct {
	kind callKind
	// argument is the place of the statement or table, typed argumentType.
	argument     int
	argumentType string
	// results are the types its first result may have, any when empty.
	results []string
}

var databaseMethods = map[string]databaseMethod{
	"Exec":     {queryCall, 1, "string", []string{commandTag}},
	"Query":    {queryCall, 1, "string", []string{pgxRows}},
	"QueryRow": {queryCall, 1, "string", []string{pgxRow}},
	"Queue":    {queryCall, 0, "string", []string{"*github.com/jackc/pgx/v5.QueuedQuery"}},
	"Prepare":  {queryCall, 2, "string", []string{"*github.com/jackc/pgx/v5/pgconn.StatementDescription"}},
	"CopyFrom": {copyCall, 1, pgxIdentifier, nil},
}

func (m databaseMethod) matches(sig *types.Signature) bool {
	if sig.Params().Len() <= m.argument || sig.Params().At(m.argument).Type().String() != m.argumentType {
		return false
	}
	if m.results == nil {
		return true
	}
	return sig.Results().Len() > 0 && slices.Contains(m.results, sig.Results().At(0).Type().String())
}

// copyTarget reads the table of a pgx.Identifier written out as a literal.
func copyTarget(v ssa.Value) (string, bool) {
	slice, ok := v.(*ssa.Slice)
	if !ok {
		return "", false
	}
	alloc, ok := slice.X.(*ssa.Alloc)
	if !ok {
		return "", false
	}
	parts := map[int64]string{}
	for _, ref := range *alloc.Referrers() {
		index, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		at, ok := index.Index.(*ssa.Const)
		if !ok {
			return "", false
		}
		for _, use := range *index.Referrers() {
			store, ok := use.(*ssa.Store)
			if !ok {
				return "", false
			}
			part, ok := constantString(store.Val)
			if !ok {
				return "", false
			}
			parts[at.Int64()] = part
		}
	}
	names := make([]string, len(parts))
	for i := range names {
		part, ok := parts[int64(i)]
		if !ok {
			return "", false
		}
		names[i] = part
	}
	return strings.Join(names, "."), len(names) > 0
}

func constantString(v ssa.Value) (string, bool) {
	c, ok := v.(*ssa.Const)
	if !ok || c.Value == nil || c.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(c.Value), true
}

// text returns every value the string v can have. bound holds the values of
// the parameters of a function whose result is being worked out.
func (w *walk) text(v ssa.Value, bound map[*ssa.Parameter][]string, visiting map[ssa.Value]bool) ([]string, bool) {
	if s, ok := constantString(v); ok {
		return []string{s}, true
	}
	if visiting[v] {
		return nil, false
	}
	visiting[v] = true
	defer delete(visiting, v)

	switch v := v.(type) {
	case *ssa.BinOp:
		return w.joined(v, bound, visiting)
	case *ssa.Phi:
		return w.union(v.Edges, bound, visiting)
	case *ssa.ChangeType:
		return w.text(v.X, bound, visiting)
	case *ssa.Parameter:
		if values, ok := bound[v]; ok {
			return values, true
		}
		return w.parameterText(v, visiting)
	case *ssa.Call:
		return w.resultText(v.Common(), bound, visiting)
	}
	values, ok := w.sources(v)
	if !ok {
		return nil, false
	}
	return w.union(values, bound, visiting)
}

// joined is the text of a concatenation.
func (w *walk) joined(v *ssa.BinOp, bound map[*ssa.Parameter][]string, visiting map[ssa.Value]bool) ([]string, bool) {
	if v.Op != token.ADD {
		return nil, false
	}
	left, ok := w.text(v.X, bound, visiting)
	if !ok {
		return nil, false
	}
	right, ok := w.text(v.Y, bound, visiting)
	if !ok {
		return nil, false
	}
	var texts []string
	for _, l := range left {
		for _, r := range right {
			texts = append(texts, l+r)
		}
	}
	return texts, true
}

// sources returns the values a value read from a variable, a struct or a list
// can come from.
func (w *walk) sources(v ssa.Value) ([]ssa.Value, bool) {
	switch v := v.(type) {
	case *ssa.FreeVar:
		return w.bindings(v)
	case *ssa.Field:
		return w.fieldValues(v.X.Type(), v.Field)
	case *ssa.UnOp:
		if v.Op != token.MUL {
			return nil, false
		}
		switch address := v.X.(type) {
		case *ssa.FieldAddr:
			return w.fieldValues(structOf(address), address.Field)
		case *ssa.IndexAddr:
			return w.elements(address.X)
		default:
			return w.stored(address)
		}
	}
	return nil, false
}

// structOf is the struct type whose field address names.
func structOf(address *ssa.FieldAddr) types.Type {
	return address.X.Type().Underlying().(*types.Pointer).Elem()
}

func (w *walk) union(values []ssa.Value, bound map[*ssa.Parameter][]string, visiting map[ssa.Value]bool) ([]string, bool) {
	var all []string
	for _, v := range values {
		texts, ok := w.text(v, bound, visiting)
		if !ok {
			return nil, false
		}
		all = append(all, texts...)
	}
	slices.Sort(all)
	return slices.Compact(all), len(all) > 0
}

// parameterText takes the union of what the reached callers pass.
func (w *walk) parameterText(param *ssa.Parameter, visiting map[ssa.Value]bool) ([]string, bool) {
	f := param.Parent()
	index := slices.Index(f.Params, param)
	var args []ssa.Value
	for _, call := range w.calls[f] {
		i := index
		if call.IsInvoke() {
			i-- // the receiver is not among the arguments
		}
		if i < 0 || i >= len(call.Args) {
			return nil, false
		}
		args = append(args, call.Args[i])
	}
	return w.union(args, nil, visiting)
}

// bindings returns what a closure captured in the free variable.
func (w *walk) bindings(v *ssa.FreeVar) ([]ssa.Value, bool) {
	f := v.Parent()
	index := slices.Index(f.FreeVars, v)
	var values []ssa.Value
	for _, closure := range w.closures[f] {
		values = append(values, closure.Bindings[index])
	}
	return values, len(values) > 0
}

// stored returns every value stored at the address of a local or package
// variable.
func (w *walk) stored(address ssa.Value) ([]ssa.Value, bool) {
	var refs []ssa.Instruction
	switch a := address.(type) {
	case *ssa.Alloc:
		refs = *a.Referrers()
	case *ssa.Global:
		init := a.Pkg.Func("init")
		for _, block := range init.Blocks {
			refs = append(refs, block.Instrs...)
		}
	case *ssa.FreeVar:
		bindings, ok := w.bindings(a)
		if !ok {
			return nil, false
		}
		var values []ssa.Value
		for _, binding := range bindings {
			stored, ok := w.stored(binding)
			if !ok {
				return nil, false
			}
			values = append(values, stored...)
		}
		return values, true
	default:
		return nil, false
	}
	var values []ssa.Value
	for _, ref := range refs {
		if store, ok := ref.(*ssa.Store); ok && store.Addr == address {
			values = append(values, store.Val)
		}
	}
	return values, len(values) > 0
}

// fieldValues returns every value the reached code stores in the field of a
// struct of type t: the statements of a list or a table of structs written in
// the code. Structs of the same type share their values, so it may name more
// than one load can see, never less.
func (w *walk) fieldValues(t types.Type, field int) ([]ssa.Value, bool) {
	if w.fields == nil {
		w.fields = w.fieldStores()
	}
	var values []ssa.Value
	for address, stored := range w.fields {
		if address.Field == field && types.Identical(structOf(address), t) {
			values = append(values, stored...)
		}
	}
	return values, len(values) > 0
}

// fieldStores are the values the reached functions and the package
// initializers store in struct fields, by the address they store them at.
func (w *walk) fieldStores() map[*ssa.FieldAddr][]ssa.Value {
	funcs := make([]*ssa.Function, 0, len(w.seen))
	for f := range w.seen {
		funcs = append(funcs, f)
	}
	for _, pkg := range w.p.packages {
		funcs = append(funcs, pkg.Func("init"))
	}
	stores := map[*ssa.FieldAddr][]ssa.Value{}
	for _, f := range funcs {
		for _, block := range f.Blocks {
			for _, instr := range block.Instrs {
				if store, ok := instr.(*ssa.Store); ok {
					if address, ok := store.Addr.(*ssa.FieldAddr); ok {
						stores[address] = append(stores[address], store.Val)
					}
				}
			}
		}
	}
	return stores
}

// elements returns the values of an array or slice written out as a literal,
// in a function or in a package variable.
func (w *walk) elements(v ssa.Value) ([]ssa.Value, bool) {
	switch v := v.(type) {
	case *ssa.Slice:
		return w.elements(v.X)
	case *ssa.UnOp:
		stored, ok := w.stored(v.X)
		if !ok {
			return nil, false
		}
		var values []ssa.Value
		for _, s := range stored {
			elements, ok := w.elements(s)
			if !ok {
				return nil, false
			}
			values = append(values, elements...)
		}
		return values, true
	case *ssa.Alloc:
		return literalElements(v)
	}
	return nil, false
}

// literalElements returns the values stored in the elements of the array
// literal at alloc.
func literalElements(alloc *ssa.Alloc) ([]ssa.Value, bool) {
	var values []ssa.Value
	for _, ref := range *alloc.Referrers() {
		index, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		for _, use := range *index.Referrers() {
			if store, ok := use.(*ssa.Store); ok && store.Addr == index {
				values = append(values, store.Val)
			}
		}
	}
	return values, len(values) > 0
}

// resultText works out what a function of the module returns for the
// arguments of the call.
func (w *walk) resultText(call *ssa.CallCommon, bound map[*ssa.Parameter][]string, visiting map[ssa.Value]bool) ([]string, bool) {
	f := call.StaticCallee()
	if f == nil || f.Blocks == nil {
		return nil, false
	}
	params := map[*ssa.Parameter][]string{}
	for i, param := range f.Params {
		if texts, ok := w.text(call.Args[i], bound, visiting); ok {
			params[param] = texts
		}
	}
	var results []ssa.Value
	for _, block := range f.Blocks {
		for _, instr := range block.Instrs {
			if ret, ok := instr.(*ssa.Return); ok && len(ret.Results) > 0 {
				results = append(results, ret.Results[0])
			}
		}
	}
	return w.union(results, params, visiting)
}
