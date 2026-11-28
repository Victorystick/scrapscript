package eval

import (
	"slices"

	"github.com/Victorystick/scrapscript/ast"
	"github.com/Victorystick/scrapscript/label"
)

// Inlining, the first optimisation: it translates the lowered core into a
// new one, in which a call of a known function, one whose value the
// compiler can see, is a known call, or a match of a copy of its arms in
// the caller's frame. Lowering's output is left as it is.
//
// A call's function is known if it is a lambda, or a variable whose
// binding's value is one, through where-groups' bodies and the fields of
// record literals, here or in the scraps it refers to. A known function of
// as many arguments as the call passes is inlined if it isn't recursive,
// if what it refers to is written wherever the call is, and if it is small
// enough or only called there. Its copy is of its arms as translated
// already, with inlined calls in them, and with fresh binders for the
// names that they bind, and fresh uses for its lambdas, which print as the
// ones they were copied from.

// The most nodes that a function may have to be inlined by size, and the
// most nodes that may be inlined so into one function. An inlined call
// keeps its slots in the caller's frame, so inlining more can make frames
// so large that calls get slower; BENCHMARK.md has the sweep.
const (
	inlineMax    = 40
	inlineBudget = 4 * inlineMax
)

// An inliner translates a lowered core, in, into c.
type inliner struct {
	c  *compiler
	in core

	// How many variables read each binder in the lowered core.
	reads []int32
	// Per binder of the output: its binding's value, or none; the lambda
	// that a recursive binding's closure is made of, in the lowered core,
	// or none; and whether it is written where the code being translated
	// is, outside the arms and lambdas left.
	vals    []cnode
	made    []cnode
	written []bool
	// The binders written in the arms and lambdas being translated, in
	// order, and the source of the nodes being made.
	defs []int32
	src  int32
	// How many more nodes may be inlined by size into the function being
	// translated.
	budget int
	// The known calls of recursive functions whose lambdas aren't made
	// yet: the index in extra of the lambda, and the binder.
	pending []int32
	// The size of each lambda made, and its free binders, once computed.
	sizes map[cnode]int32
	frees map[cnode][]int32

	// While copying a lambda's arms: the copy of each binder that they
	// bind, or -1, the binders copied, and the copies of their lambdas.
	subst   []int32
	renamed []int32
	copies  map[cnode]cnode
}

// inline replaces c's core with an optimised one.
func (c *compiler) inline() {
	in := c.core
	nb := len(c.binders)
	p := inliner{
		c: c, in: in, budget: inlineBudget,
		reads: make([]int32, nb), vals: make([]cnode, nb), made: make([]cnode, nb), written: make([]bool, nb),
		sizes: make(map[cnode]int32), frees: make(map[cnode][]int32), copies: make(map[cnode]cnode),
	}
	for n, o := range in.ops {
		if o == opVar {
			p.reads[in.data[n].a]++
		}
	}
	c.ops = make([]op, 0, len(in.ops))
	c.data = make([]data, 0, len(in.data))
	c.at = make([]ast.Node, 0, len(in.at))
	c.extra = make([]int32, 0, len(in.extra))
	c.spans = []span{{0, in.spans[0].src}}
	p.src = in.spans[0].src
	c.node(opNone, 0, 0, ast.None)
	c.root = p.expr(in.root)
}

// source returns the source of the lowered node n.
func (p *inliner) source(n cnode) int32 {
	i, _ := slices.BinarySearchFunc(p.in.spans, n+1, func(s span, n cnode) int {
		return int(s.start - n)
	})
	return p.in.spans[i-1].src
}

// outSource returns the source of the node n made.
func (p *inliner) outSource(n cnode) int32 {
	i, _ := slices.BinarySearchFunc(p.c.spans, n+1, func(s span, n cnode) int {
		return int(s.start - n)
	})
	return p.c.spans[i-1].src
}

// mark starts a span for the next node if its source differs.
func (p *inliner) mark() {
	n := cnode(len(p.c.ops))
	if last := &p.c.spans[len(p.c.spans)-1]; last.src != p.src {
		if last.start == n {
			last.src = p.src
		} else {
			p.c.spans = append(p.c.spans, span{n, p.src})
		}
	}
}

func (p *inliner) node(o op, a, b int32, x ast.Node) cnode {
	p.mark()
	return p.c.node(o, a, b, x)
}

func (p *inliner) span(o op, xs []int32, x ast.Node) cnode {
	p.mark()
	return p.c.span(o, xs, x)
}

// grow makes room for the binders added.
func (p *inliner) grow() {
	for len(p.vals) < len(p.c.binders) {
		p.vals = append(p.vals, none)
		p.made = append(p.made, none)
		p.written = append(p.written, false)
	}
}

// write notes that the binder b is written here.
func (p *inliner) write(b int32) {
	p.written[b] = true
	p.defs = append(p.defs, b)
}

// forget unwrites the binders written since mark, whose arm or lambda is
// left.
func (p *inliner) forget(mark int) {
	for _, b := range p.defs[mark:] {
		p.written[b] = false
	}
	p.defs = p.defs[:mark]
}

func (p *inliner) exprs(ns []int32) []int32 {
	xs := make([]int32, len(ns))
	for i, n := range ns {
		xs[i] = int32(p.expr(cnode(n)))
	}
	return xs
}

// expr translates the lowered expression n.
func (p *inliner) expr(n cnode) cnode {
	in := &p.in
	d, x := in.data[n], in.at[n]
	switch o := in.ops[n]; o {
	case opConst, opVar:
		return p.node(o, d.a, 0, x)
	case opCall:
		return p.call(n, cnode(d.a), []int32{d.b})
	case opCallN:
		r := in.range_(n)
		return p.call(n, cnode(r[0]), r[1:])
	case opAddInt, opSubInt, opMulInt, opAddFloat, opSubFloat, opMulFloat,
		opAppendList, opAppendBytes, opPrependList, opPrependBytes,
		opConcatList, opConcatText, opConcatBytes:
		a := p.expr(cnode(d.a))
		return p.node(o, int32(a), int32(p.expr(cnode(d.b))), x)
	case opCompose:
		first, second, u := in.compose(n)
		f := p.expr(first)
		return p.span(o, []int32{int32(f), int32(p.expr(second)), u}, x)
	case opLambda:
		return p.lambda(n)
	case opFill:
		l := p.lambda(cnode(d.a))
		return p.node(o, int32(l), d.b, x)
	case opWhere:
		return p.where(n)
	case opRecord:
		rest, _, fields := in.record(n)
		r := in.range_(n)
		xs := slices.Clone(r[:2])
		if rest != none {
			xs[0] = int32(p.expr(rest))
		}
		for i := 0; i < len(fields); i += 2 {
			xs = append(xs, fields[i], int32(p.expr(cnode(fields[i+1]))))
		}
		return p.span(o, xs, x)
	case opAccess, opField:
		return p.node(o, int32(p.expr(cnode(d.a))), d.b, x)
	case opList:
		return p.span(o, p.exprs(in.range_(n)), x)
	case opVariant:
		v := none
		if cnode(d.b) != none {
			v = p.expr(cnode(d.b))
		}
		return p.node(o, d.a, int32(v), x)
	}
	panic("unhandled op")
}

// where translates a where-group, noting its bindings' values.
func (p *inliner) where(n cnode) cnode {
	in := &p.in
	r := in.range_(n)
	xs := []int32{0}
	root := n == in.root
	src := p.src
	for i := 1; i < len(r); i += 2 {
		b, v := r[i], cnode(r[i+1])
		if b < 0 {
			// A closure made before its lambda's captures.
			p.made[-1-b] = v
			p.write(-1 - b)
			xs = append(xs, b, -1)
			continue
		}
		if root {
			// A scrap that the root refers to, with a budget of its own.
			p.src, p.budget = p.source(v), inlineBudget
		}
		val := p.expr(v)
		p.vals[b] = val
		if p.made[b] == none {
			p.write(b)
		} else {
			// The lambda of its closure, which the closure made before
			// stands for, and its known calls.
			l := p.fn(val)
			for j, k := range slices.Backward(xs) {
				if j%2 == 1 && k == -1-b {
					xs[j+1] = int32(l)
				}
			}
			for j := 0; j < len(p.pending); j += 2 {
				if p.pending[j+1] == b {
					p.c.extra[p.pending[j]] = int32(l)
				}
			}
		}
		xs = append(xs, b, int32(val))
	}
	if root {
		p.src, p.budget = src, inlineBudget
	}
	xs[0] = int32(p.expr(cnode(r[0])))
	return p.span(opWhere, xs, in.at[n])
}

// fn returns the lambda of a recursive binding's value v, made: its fill,
// perhaps as the body of a where.
func (p *inliner) fn(v cnode) cnode {
	c := p.c
	for c.ops[v] == opWhere {
		v = cnode(c.extra[c.data[v].a])
	}
	return cnode(c.data[v].a)
}

// lambda translates a lambda, whose arms are a scope of their own and have
// a budget of their own.
func (p *inliner) lambda(n cnode) cnode {
	in := &p.in
	r := in.range_(n)
	u, arity, arms := r[0], int(r[1]), r[2:]
	budget := p.budget
	p.budget = inlineBudget
	start := int32(len(p.c.ops))
	xs := []int32{u, int32(arity)}
	for i := 0; i < len(arms); i += arity + 1 {
		xs = p.arm(xs, arms[i:i+arity+1], arity)
	}
	p.budget = budget
	l := p.span(opLambda, xs, in.at[n])
	p.sizes[l] = int32(l) - start + 1
	return l
}

// arm appends to xs the translation of an arm, its k patterns and its body.
func (p *inliner) arm(xs, arm []int32, k int) []int32 {
	mark := len(p.defs)
	for _, pat := range arm[:k] {
		xs = append(xs, int32(p.pattern(cnode(pat))))
	}
	xs = append(xs, int32(p.expr(cnode(arm[k]))))
	p.forget(mark)
	return xs
}

// pattern translates a pattern, noting the binders it writes.
func (p *inliner) pattern(n cnode) cnode {
	in := &p.in
	d, x, o := in.data[n], in.at[n], in.ops[n]
	switch o {
	case patBind, patArg:
		p.write(d.a)
		return p.node(o, d.a, d.b, x)
	case patWild, patLiteral:
		return p.node(o, d.a, d.b, x)
	case patVariant:
		v := none
		if cnode(d.b) != none {
			v = p.pattern(cnode(d.b))
		}
		return p.node(o, d.a, int32(v), x)
	case patCons, patSnoc, patConsBytes, patSnocBytes:
		a := p.pattern(cnode(d.a))
		return p.node(o, int32(a), int32(p.pattern(cnode(d.b))), x)
	}
	// The rest are spans, whose patterns are in the same order as the
	// lowered ones, and are written in that order; their other operands
	// stay.
	xs := slices.Clone(in.range_(n))
	for _, i := range p.subpatterns(o, xs) {
		xs[i] = int32(p.pattern(cnode(xs[i])))
	}
	return p.span(o, xs, x)
}

// subpatterns returns the indices of the patterns among the operands xs of
// a pattern of op o, in the order that lowering made them.
func (p *inliner) subpatterns(o op, xs []int32) []int {
	var is []int
	switch o {
	case patRecord:
		for i := 3; i < len(xs); i += 2 {
			is = append(is, i)
		}
		if cnode(xs[0]) != none {
			is = append(is, 0)
		}
	case patSplit:
		k := 3 + len(p.c.shapes[xs[2]].labels)
		for i := k + 1; i < len(xs); i += 2 {
			is = append(is, i)
		}
		is = append(is, 0)
	case patList:
		for i := range xs {
			is = append(is, i)
		}
	case patPrefix:
		for i := 1; i < len(xs); i++ {
			is = append(is, i)
		}
		is = append(is, 0)
	case patSuffix:
		for i := range xs {
			is = append(is, i)
		}
	}
	return is
}

// call translates the call n of fn to args.
func (p *inliner) call(n, fn cnode, args []int32) cnode {
	in := &p.in
	x := in.at[n]
	if in.ops[fn] == opLambda && int(in.extra[in.data[fn].a+1]) == len(args) {
		// A lambda applied to all its arguments is a match of its arms.
		return p.apply(fn, args)
	}
	callee, l, recursive := p.known(fn)
	if l != none && p.arity(l) == len(args) {
		if !recursive && p.inlinable(fn, l) {
			vs := p.exprs(args)
			return p.copy(l, callee, vs)
		}
		xs := []int32{int32(l), int32(p.expr(fn))}
		return p.span(opCallKnown, append(xs, p.exprs(args)...), x)
	}
	if b := callee; l == none && b >= 0 && in.ops[fn] == opVar && p.made[b] != none && p.vals[b] == none {
		// A recursive function whose lambda isn't made yet.
		if int(in.extra[in.data[p.made[b]].a+1]) == len(args) {
			xs := []int32{-1, int32(p.expr(fn))}
			k := p.span(opCallKnown, append(xs, p.exprs(args)...), x)
			p.pending = append(p.pending, p.c.data[k].a, b)
			return k
		}
	}
	f := p.expr(fn)
	if len(args) == 1 {
		return p.node(opCall, int32(f), int32(p.expr(cnode(args[0]))), x)
	}
	return p.span(opCallN, append([]int32{int32(f)}, p.exprs(args)...), x)
}

// apply translates the lambda l applied to all its arguments as a match of
// its arms, in the current frame.
func (p *inliner) apply(l cnode, args []int32) cnode {
	in := &p.in
	r := in.range_(l)
	arity, arms := int(r[1]), r[2:]
	vs := p.exprs(args)
	var xs []int32
	o := opMatch
	if arity == 1 {
		xs = []int32{vs[0], notInlined}
	} else {
		o = opMatchN
		xs = append([]int32{int32(arity), notInlined}, vs...)
	}
	for i := 0; i < len(arms); i += arity + 1 {
		xs = p.arm(xs, arms[i:i+arity+1], arity)
	}
	return p.span(o, xs, in.at[l])
}

// arity returns the number of arguments that the lambda l made takes.
func (p *inliner) arity(l cnode) int {
	return int(p.c.extra[p.c.data[l].a+1])
}

// known returns the lambda made that the lowered expression fn evaluates
// to a closure of, if the compiler can see it, whether it is recursive,
// and the binder that fn refers to it by, or noName.
func (p *inliner) known(fn cnode) (callee int32, l cnode, recursive bool) {
	in := &p.in
	callee = noName
	var key int32
	access := in.ops[fn] == opAccess || in.ops[fn] == opField
	if access {
		fn, key = cnode(in.data[fn].a), in.data[fn].b
	}
	if in.ops[fn] != opVar {
		return callee, none, false
	}
	callee = in.data[fn].a
	v := p.vals[callee]
	if access {
		v = p.field(v, in.ops[fn] == opField, key)
	}
	l, recursive = p.resolve(v)
	return callee, l, recursive
}

// field returns the value of the field key of the record literal that the
// node v made evaluates to, if it is one; key is an index in its shape if
// byIndex, or else a label.
func (p *inliner) field(v cnode, byIndex bool, key int32) cnode {
	c := p.c
	for v != none {
		switch c.ops[v] {
		case opVar:
			v = p.vals[c.data[v].a]
			continue
		case opWhere:
			v = cnode(c.extra[c.data[v].a])
			continue
		case opRecord:
			rest, s, fields := c.record(v)
			if rest != none {
				return none
			}
			for i := 0; i < len(fields); i += 2 {
				if fields[i] == key || !byIndex && s.labels[fields[i]] == label.ID(key) {
					return cnode(fields[i+1])
				}
			}
		}
		return none
	}
	return none
}

// resolve returns the lambda made that the node v evaluates to a closure
// of, if it does, and whether it is recursive.
func (p *inliner) resolve(v cnode) (cnode, bool) {
	c := p.c
	recursive := false
	for v != none {
		switch c.ops[v] {
		case opLambda:
			return v, recursive
		case opFill:
			v, recursive = cnode(c.data[v].a), true
		case opWhere:
			v = cnode(c.extra[c.data[v].a])
		case opVar:
			v = p.vals[c.data[v].a]
		default:
			return none, false
		}
	}
	return none, false
}

// inlinable reports whether a call of fn, whose value is the lambda l, may
// be inlined here: if what l refers to is written here, and l is small
// enough, or fn is its only reference.
func (p *inliner) inlinable(fn, l cnode) bool {
	for _, b := range p.free(l) {
		if !p.written[b] {
			return false
		}
	}
	size := p.sizes[l]
	switch {
	case p.in.ops[fn] == opVar && p.reads[p.in.data[fn].a] == 1:
	case size <= inlineMax && size <= int32(p.budget):
		p.budget -= int(size)
	default:
		return false
	}
	return true
}

// free returns the binders that the lambda l made refers to and that it
// doesn't bind, including the callees of the calls inlined into it.
func (p *inliner) free(l cnode) []int32 {
	if fs, ok := p.frees[l]; ok {
		return fs
	}
	c := p.c
	start := l - cnode(p.sizes[l]) + 1
	bound := map[int32]bool{}
	var refs []int32
	for n := start; n <= l; n++ {
		d := c.data[n]
		switch c.ops[n] {
		case patBind, patArg:
			bound[d.a] = true
		case opWhere:
			_, binds := c.where(n)
			for i := 0; i < len(binds); i += 2 {
				bound[binds[i]] = true
			}
		case opVar:
			refs = append(refs, d.a)
		case opMatch:
			_, callee, _ := c.match(n)
			refs = append(refs, callee)
		case opMatchN:
			callee, _, _ := c.matchN(n)
			refs = append(refs, callee)
		}
	}
	var fs []int32
	for _, b := range refs {
		if b >= 0 && !bound[b] && !slices.Contains(fs, b) {
			fs = append(fs, b)
		}
	}
	p.frees[l] = fs
	return fs
}

// copy makes a match of a copy of the arms of the lambda l made, which
// callee refers to, applied to the arguments vs made.
func (p *inliner) copy(l cnode, callee int32, vs []int32) cnode {
	c := p.c
	src := p.src
	p.src = p.outSource(l)
	for len(p.subst) < len(c.binders) {
		p.subst = append(p.subst, -1)
	}
	r := c.range_(l)
	arity, arms := int(r[1]), slices.Clone(r[2:])
	var xs []int32
	o := opMatch
	if arity == 1 {
		xs = []int32{vs[0], callee}
	} else {
		o = opMatchN
		xs = append([]int32{int32(arity), callee}, vs...)
	}
	start := l - cnode(p.sizes[l]) + 1
	var pending []int32
	for _, a := range arms {
		xs = append(xs, int32(p.clone(cnode(a), start, l, &pending)))
	}
	// Known calls of lambdas in the copy that were copied after them.
	for i := 0; i < len(pending); i += 2 {
		c.extra[pending[i]] = int32(p.copies[cnode(pending[i+1])])
	}
	p.src = p.outSource(l)
	m := p.span(o, xs, c.at[l])
	p.src = src
	// The copies are done with.
	for _, b := range p.renamed {
		p.subst[b] = -1
	}
	p.renamed = p.renamed[:0]
	clear(p.copies)
	return m
}

// rename returns the copy of the binder b, if it is bound in the code
// being copied.
func (p *inliner) rename(b int32) int32 {
	if b >= 0 && int(b) < len(p.subst) && p.subst[b] >= 0 {
		return p.subst[b]
	}
	return b
}

// fresh makes a copy of the binder b, for the code being copied.
func (p *inliner) fresh(b int32) int32 {
	c := p.c
	nb := int32(len(c.binders))
	bd := c.binders[b]
	bd.slot = -1
	c.binders = append(c.binders, bd)
	p.subst[b] = nb
	p.renamed = append(p.renamed, b)
	p.subst = append(p.subst, -1)
	p.grow()
	return nb
}

// clones copies each of the nodes ns made.
func (p *inliner) clones(ns []int32, start, end cnode, pending *[]int32) []int32 {
	xs := make([]int32, len(ns))
	for i, n := range ns {
		xs[i] = int32(p.clone(cnode(n), start, end, pending))
	}
	return xs
}

// clone copies the node n made, of the lambda from start to end that is
// being inlined, renaming the binders it binds. Known calls of lambdas in
// it that aren't copied yet go in pending.
func (p *inliner) clone(n, start, end cnode, pending *[]int32) cnode {
	c := p.c
	d, x := c.data[n], c.at[n]
	o := c.ops[n]
	var m cnode
	switch o {
	case opConst, patWild, patLiteral:
		m = p.copyNode(n, o, d.a, d.b, x)
	case opVar:
		m = p.copyNode(n, o, p.rename(d.a), 0, x)
	case patBind, patArg:
		m = p.copyNode(n, o, p.fresh(d.a), d.b, x)
	case opCall, opAddInt, opSubInt, opMulInt, opAddFloat, opSubFloat, opMulFloat,
		opAppendList, opAppendBytes, opPrependList, opPrependBytes,
		opConcatList, opConcatText, opConcatBytes,
		patCons, patSnoc, patConsBytes, patSnocBytes:
		a := p.clone(cnode(d.a), start, end, pending)
		m = p.copyNode(n, o, int32(a), int32(p.clone(cnode(d.b), start, end, pending)), x)
	case opAccess, opField:
		m = p.copyNode(n, o, int32(p.clone(cnode(d.a), start, end, pending)), d.b, x)
	case opVariant, patVariant:
		v := none
		if cnode(d.b) != none {
			v = p.clone(cnode(d.b), start, end, pending)
		}
		m = p.copyNode(n, o, d.a, int32(v), x)
	case opFill:
		l := p.clone(cnode(d.a), start, end, pending)
		m = p.copyNode(n, o, int32(l), p.rename(d.b), x)
	default:
		m = p.cloneSpan(n, start, end, pending)
	}
	if o == opLambda {
		p.copies[n] = m
	}
	return m
}

// copyNode makes the copy of the node n.
func (p *inliner) copyNode(n cnode, o op, a, b int32, x ast.Node) cnode {
	p.src = p.outSource(n)
	return p.node(o, a, b, x)
}

// cloneSpan copies the node n made, whose operands are a span.
func (p *inliner) cloneSpan(n, start, end cnode, pending *[]int32) cnode {
	c := p.c
	o, x := c.ops[n], c.at[n]
	xs := slices.Clone(c.range_(n))
	cl := func(i int) {
		if cnode(xs[i]) != none {
			xs[i] = int32(p.clone(cnode(xs[i]), start, end, pending))
		}
	}
	known, waits := -1, int32(-1)
	switch o {
	case opCallN, opList:
		for i := range xs {
			cl(i)
		}
	case opCallKnown:
		for i := 1; i < len(xs); i++ {
			cl(i)
		}
		if l := cnode(xs[0]); start <= l && l <= end {
			if m, ok := p.copies[l]; ok {
				xs[0] = int32(m)
			} else {
				known = int(xs[0])
			}
		} else if xs[0] < 0 {
			// It waits for a recursive function's lambda, and so does
			// its copy.
			for i := 0; i < len(p.pending); i += 2 {
				if p.pending[i] == c.data[n].a {
					waits = p.pending[i+1]
				}
			}
		}
	case opCompose:
		cl(0)
		cl(1)
		xs[2] = p.copyUses(xs[2])
	case opLambda:
		xs[0] = p.copyUses(xs[0])
		for i := 2; i < len(xs); i++ {
			cl(i)
		}
	case opMatch:
		cl(0)
		xs[1] = p.rename(xs[1])
		for i := 2; i < len(xs); i++ {
			cl(i)
		}
	case opMatchN:
		xs[1] = p.rename(xs[1])
		for i := 2; i < len(xs); i++ {
			cl(i)
		}
	case opWhere:
		for i := 1; i < len(xs); i += 2 {
			if b := xs[i]; b < 0 {
				xs[i] = -1 - p.fresh(-1-b)
				// Its lambda, which its binding's value fills in, is
				// copied with that value.
				continue
			}
			v := p.clone(cnode(xs[i+1]), start, end, pending)
			xs[i+1] = int32(v)
			if b := xs[i]; p.subst[b] < 0 {
				p.fresh(b)
				// Its value's uses were copied before it was.
				switch c.ops[v] {
				case opLambda:
					c.uses[c.extra[c.data[v].a]].home = p.subst[b]
				case opCompose:
					c.uses[c.extra[c.data[v].a+2]].home = p.subst[b]
				}
			}
			xs[i] = p.rename(xs[i])
		}
		// The lambdas of the closures made before them.
		for i := 1; i < len(xs); i += 2 {
			if xs[i] < 0 {
				xs[i+1] = int32(p.copies[cnode(c.range_(n)[i+1])])
			}
		}
		cl(0)
	case opRecord:
		cl(0)
		for i := 3; i < len(xs); i += 2 {
			cl(i)
		}
	default:
		for _, i := range p.subpatterns(o, xs) {
			cl(i)
		}
	}
	p.src = p.outSource(n)
	m := p.span(o, xs, x)
	if known >= 0 {
		*pending = append(*pending, p.c.data[m].a, int32(known))
	}
	if waits >= 0 {
		p.pending = append(p.pending, p.c.data[m].a, waits)
	}
	return m
}

// copyUses copies the uses u of code being copied, with its names renamed.
func (p *inliner) copyUses(u int32) int32 {
	c := p.c
	us := c.uses[u]
	us.free = slices.Clone(us.free)
	for i, r := range us.free {
		us.free[i].b = p.rename(r.b)
	}
	us.home = p.rename(us.home)
	c.uses = append(c.uses, us)
	return int32(len(c.uses) - 1)
}
