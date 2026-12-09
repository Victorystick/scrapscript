package eval

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Victorystick/scrapscript/ast"
	"github.com/Victorystick/scrapscript/label"
	"github.com/Victorystick/scrapscript/parser"
	"github.com/Victorystick/scrapscript/types"
)

// The tests below compare a core with an S-expression that dump writes,
// with the slots and captures that allocation assigned.
//
// @ reads a slot and > writes one. Writes always go to the current frame.
//
// Expressions:
//
//	1, "a", list/length  a constant: a literal or a builtin, as it prints
//	@s                   reads slot s of the current frame
//	&i                   reads capture i of the running function
//	(f x)                a call; pipes are calls too
//	(f! x)               a call of a function that is a where-bound function
//	                     literal, with all its arguments
//	(+ a b)              an operator: + - * +< >+ ++, suffixed with float,
//	                     text or bytes unless on ints or lists
//	{ k = v ..r }        a record, based on r if ..r is there
//	{ k[i] = v ..r }     a record based on r of a closed type, whose field k
//	                     is at index i
//	r.k                  a field access
//	r.k[i]               an access of the field k of a record of a closed
//	                     type, at index i
//	[a, b]               a list
//	#t, (#t p)           a tag, without and with a payload
//	(body ; >s v ; …)    a where: each binding writes the value v into slot
//	                     s of the current frame, in evaluation order, then
//	                     body is evaluated
//	… ; >s new           before a recursive component's bindings, makes
//	                     a closure in slot s without its captures
//	(fill @s l)          fills in the captures of the closure in slot s,
//	                     made for the lambda l, and is that closure
//	(>> uses f g)        a composition, f applied first; << is flipped
//	(fn/n [c, …] uses | p -> b | …)
//	                     a lambda whose frame has n slots, what it captures
//	                     when it is made (@s or &i, read where it is made),
//	                     and its arms: a pattern and a body each; a Func
//	                     node has one arm
//
// Patterns:
//
//	>s                   matches anything, writing it into slot s of the
//	                     lambda's frame
//	_                    matches anything
//	1, "a"               matches a literal
//	(#t p)               matches a tag, and its payload with p
//	{ k = p ..r }        matches fields, and the remaining record with r
//	{ k[i] = p ..r }     the same, on a record of a closed type, whose field
//	                     k is at index i
//	[p, q]               matches a list of exactly that length
//	(>+ h t), (+< i l)   matches a non-empty list by head and tail, or by
//	                     init and last element; suffixed with bytes, the
//	                     same of bytes
//	(++ [p] r), (++ r [p])
//	                     matches a list by a prefix or suffix of elements,
//	                     and the rest
//
// A lambda's or composition's uses is what its code refers to, for printing
// it as a value. It lists its free names, once per occurrence in source
// order, and then its home:
//
//	^name&i              a value binder named name, which is the lambda's
//	                     capture i
//	^name:               a sort binding, which has no value; these are only
//	                     in annotations and types
//	^name                a builtin
//	home=f               the where-binding f whose value it is, if it is one,
//	                     which it prints as
//
// Names bound within the code, by its own patterns or where-groups, are not
// free and aren't listed. A composition prints as its functions, so it
// lists only its home. For example:
//
//	f = x -> x + n ; n = 1   (fn/1 [@1] ^n&0 home=f | >0 -> (+ @0 &0))
//	f = x -> x               (fn/1 home=f | >0 -> @0)
//	(x -> x + n) ; n = 1     (fn/1 [@0] ^n&0 | >0 -> (+ @0 &0))
//
// dumpVars writes the same with variables instead, as lowering makes them:
// a name x instead of @s or &i, and >x instead of >s; a binder of the same
// name as i binders before it as x'i, and a scrap's value as $i, by its
// source. Lambdas are fn, without their frames and captures, uses lists
// ^x for a captured name, and inlined calls name the function they call:
//
//	(inline f: a b | p -> q -> b)
//	                     a call of f inlined as a match of its arms, with
//	                     the arguments a and b; inline: without a name

var opStrings = map[op]string{
	opAddInt: "+", opSubInt: "-", opMulInt: "*",
	opAddFloat: "+float", opSubFloat: "-float", opMulFloat: "*float",
	opAppendList: "+<", opAppendBytes: "+<bytes",
	opPrependList: ">+", opPrependBytes: ">+bytes",
	opConcatList: "++", opConcatText: "++text", opConcatBytes: "++bytes",
	patCons: ">+", patSnoc: "+<", patConsBytes: ">+bytes", patSnocBytes: "+<bytes",
}

// A dumper writes nodes of a core as S-expressions, described above, with
// slots and captures as allocation assigned them, or with variables as
// lowering made them if vars is set.
type dumper struct {
	*core
	s    *strings.Builder
	vars bool
}

// dump writes node n of c in the notation with slots.
func (c *core) dump(s *strings.Builder, n cnode) {
	dumper{c, s, false}.dump(n)
}

// dumpVars writes node n of c in the notation with variables.
func (c *core) dumpVars(s *strings.Builder, n cnode) {
	dumper{c, s, true}.dump(n)
}

// binder writes what reads (prefix @) or writes (>) the binder b: prefix
// and its slot, or its name, prefixed only if it writes.
func (d dumper) binder(prefix string, b int32) {
	if !d.vars {
		fmt.Fprintf(d.s, "%s%d", prefix, d.binders[b].slot)
		return
	}
	if prefix != "@" {
		d.s.WriteString(prefix)
	}
	bd := d.binders[b]
	if bd.name == "" {
		fmt.Fprintf(d.s, "$%d", bd.src)
		return
	}
	// The binders before it of the same name.
	k := 0
	for _, x := range d.binders[:b] {
		if x.name == bd.name {
			k++
		}
	}
	d.s.WriteString(bd.name)
	if k > 0 {
		fmt.Fprintf(d.s, "'%d", k)
	}
}

func (d dumper) dump(n cnode) {
	s, c := d.s, d.core
	dd := c.data[n]
	switch o := c.ops[n]; o {
	case opConst, patLiteral:
		s.WriteString(printValue(c.table, c.consts[dd.a]))
	case opVar:
		switch l := c.loc[n]; {
		case d.vars:
			d.binder("", dd.a)
		case l >= 0:
			fmt.Fprintf(s, "@%d", l)
		default:
			fmt.Fprintf(s, "&%d", -1-l)
		}
	case opCall:
		d.list("(", ")", "", cnode(dd.a), cnode(dd.b))
	case opCallKnown:
		r := c.range_(n)
		s.WriteString("(")
		d.dump(cnode(r[1]))
		s.WriteString("!")
		for _, x := range r[2:] {
			s.WriteString(" ")
			d.dump(cnode(x))
		}
		s.WriteString(")")
	case opCallN:
		d.list("(", ")", "", nodes(c.range_(n))...)
	case opAddInt, opSubInt, opMulInt, opAddFloat, opSubFloat, opMulFloat,
		opAppendList, opAppendBytes, opPrependList, opPrependBytes,
		opConcatList, opConcatText, opConcatBytes, patCons, patSnoc, patConsBytes, patSnocBytes:
		d.list("("+opStrings[o]+" ", ")", "", cnode(dd.a), cnode(dd.b))
	case opCompose:
		first, second, u := c.compose(n)
		s.WriteString("(>>")
		d.uses(u)
		d.list(" ", ")", "", first, second)
	case opLambda:
		r := c.range_(n)
		u, arity, arms := r[0], int(r[1]), r[2:]
		if d.vars {
			s.WriteString("(fn")
		} else {
			size, _, _, _ := c.lambda(n)
			fmt.Fprintf(s, "(fn/%d", size)
			if caps := c.captures(n); len(caps) > 0 {
				s.WriteString(" [")
				for i, x := range caps {
					if i > 0 {
						s.WriteString(", ")
					}
					from(s, x)
				}
				s.WriteString("]")
			}
		}
		d.uses(u)
		d.arms(arms, arity)
		s.WriteString(")")
	case opMatch:
		v, callee, arms := c.match(n)
		s.WriteString("(")
		d.match(callee)
		d.dump(v)
		for i := 0; i < len(arms); i += 2 {
			s.WriteString(" | ")
			d.dump(cnode(arms[i]))
			s.WriteString(" -> ")
			d.dump(cnode(arms[i+1]))
		}
		s.WriteString(")")
	case opMatchN:
		callee, args, arms := c.matchN(n)
		if d.vars {
			s.WriteString("(")
			d.match(callee)
		} else {
			// With the slot of its first argument.
			fmt.Fprintf(s, "(match@%d ", c.loc[n])
		}
		d.list("", "", "", nodes(args)...)
		d.arms(arms, len(args))
		s.WriteString(")")
	case opWhere:
		body, binds := c.where(n)
		s.WriteString("(")
		d.dump(body)
		for i := 0; i < len(binds); i += 2 {
			s.WriteString(" ; ")
			if b := binds[i]; b < 0 {
				d.binder(">", -1-b)
				s.WriteString(" new")
				continue
			}
			d.binder(">", binds[i])
			s.WriteString(" ")
			d.dump(cnode(binds[i+1]))
		}
		s.WriteString(")")
	case opRecord, patRecord:
		rest, sh, fields := c.record(n)
		s.WriteString("{")
		for i := 0; i < len(fields); i += 2 {
			if i > 0 {
				s.WriteString(",")
			}
			key := label.ID(fields[i])
			if sh != nil {
				key = sh.labels[fields[i]]
			}
			fmt.Fprintf(s, " %s", c.labels.Name(key))
			if o == opRecord && rest != none && sh != nil {
				fmt.Fprintf(s, "[%d]", fields[i])
			}
			s.WriteString(" = ")
			d.dump(cnode(fields[i+1]))
		}
		if rest != none {
			s.WriteString(" ..")
			d.dump(rest)
		}
		s.WriteString(" }")
	case patSplit:
		rest, sh, _, _, fields := c.split(n)
		s.WriteString("{")
		for i := 0; i < len(fields); i += 2 {
			if i > 0 {
				s.WriteString(",")
			}
			fmt.Fprintf(s, " %s[%d] = ", c.labels.Name(sh.labels[fields[i]]), fields[i])
			d.dump(cnode(fields[i+1]))
		}
		s.WriteString(" ..")
		d.dump(rest)
		s.WriteString(" }")
	case opFill:
		s.WriteString("(fill ")
		d.binder("@", dd.b)
		s.WriteString(" ")
		d.dump(cnode(dd.a))
		s.WriteString(")")
	case opAccess:
		d.dump(cnode(dd.a))
		s.WriteString("." + c.labels.Name(label.ID(dd.b)))
	case opField:
		d.dump(cnode(dd.a))
		se := c.source(n)
		_, key := se.Access(c.at[n])
		fmt.Fprintf(s, ".%s[%d]", se.TokenText(key), dd.b)
	case opList, patList:
		d.list("[", "]", ", ", nodes(c.range_(n))...)
	case opVariant, patVariant:
		if cnode(dd.b) == none {
			s.WriteString("#" + c.labels.Name(label.ID(dd.a)))
		} else {
			d.list("(#"+c.labels.Name(label.ID(dd.a))+" ", ")", "", cnode(dd.b))
		}
	case patBind, patArg:
		d.binder(">", dd.a)
	case patWild:
		s.WriteString("_")
	case patPrefix:
		rest, elems := c.elems(n)
		s.WriteString("(++ ")
		d.list("[", "]", ", ", nodes(elems)...)
		s.WriteString(" ")
		d.dump(rest)
		s.WriteString(")")
	case patSuffix:
		rest, elems := c.elems(n)
		s.WriteString("(++ ")
		d.dump(rest)
		s.WriteString(" ")
		d.list("[", "]", ", ", nodes(elems)...)
		s.WriteString(")")
	default:
		fmt.Fprintf(s, "?%d", o)
	}
}

// match writes the head of a match with callee: match, or with variables,
// for an inlined call, inline and the name it calls by.
func (d dumper) match(callee int32) {
	switch {
	case !d.vars || callee == notInlined:
		d.s.WriteString("match ")
	case callee == noName:
		d.s.WriteString("inline: ")
	default:
		d.s.WriteString("inline ")
		d.binder("", callee)
		d.s.WriteString(": ")
	}
}

// arms writes arms of arity patterns and a body each.
func (d dumper) arms(arms []int32, arity int) {
	for ; len(arms) > 0; arms = arms[arity+1:] {
		d.s.WriteString(" |")
		for _, pat := range arms[:arity] {
			d.s.WriteString(" ")
			d.dump(cnode(pat))
			d.s.WriteString(" ->")
		}
		d.s.WriteString(" ")
		d.dump(cnode(arms[arity]))
	}
}

// from writes what a lambda captures, as captures returns it.
func from(s *strings.Builder, x int32) {
	if x >= 0 {
		fmt.Fprintf(s, "@%d", x)
	} else {
		fmt.Fprintf(s, "&%d", -1-x)
	}
}

func nodes(xs []int32) []cnode {
	ns := make([]cnode, len(xs))
	for i, x := range xs {
		ns[i] = cnode(x)
	}
	return ns
}

// list writes ns between open and close, separated by sep, or by spaces.
func (d dumper) list(open, close, sep string, ns ...cnode) {
	if sep == "" {
		sep = " "
	}
	d.s.WriteString(open)
	for i, n := range ns {
		if i > 0 {
			d.s.WriteString(sep)
		}
		d.dump(n)
	}
	d.s.WriteString(close)
}

// uses writes the free names of uses u, and its home.
func (d dumper) uses(u int32) {
	s, us := d.s, d.core.uses[u]
	for _, r := range us.free {
		if r.b < 0 {
			s.WriteString(" ^" + d.srcs[us.src].se.NodeText(r.ident))
			continue
		}
		switch name := d.binders[r.b].name; {
		case r.cap < 0:
			fmt.Fprintf(s, " ^%s:", name)
		case d.vars:
			fmt.Fprintf(s, " ^%s", name)
		default:
			fmt.Fprintf(s, " ^%s&%d", name, r.cap)
		}
	}
	if us.home >= 0 {
		s.WriteString(" home=" + d.binders[us.home].name)
	}
}

// compileString compiles source, with the optimisation passes if opt.
func compileString(t *testing.T, source string, opt bool) *core {
	t.Helper()
	se, err := parser.ParseExpr(source)
	if err != nil {
		t.Fatalf("parse %q: %v", source, err)
	}
	var reg types.Registry
	scope, globals := bindBuiltIns(&reg)
	// Imports are scraps of the int 0.
	var units []unit
	imports := make(types.Imports)
	deps := make(map[ast.Node]int32)
	for _, n := range se.Imports() {
		dep, err := parser.ParseExpr("0")
		if err != nil {
			t.Fatal(err)
		}
		res, err := types.Infer(&reg, scope, dep, nil)
		if err != nil {
			t.Fatal(err)
		}
		imports[n], deps[n] = res, int32(len(units))
		units = append(units, unit{se: &dep, typed: res.Nodes})
	}
	res, err := types.Infer(&reg, scope, se, imports)
	if err != nil {
		t.Errorf("check %q: %v", source, err)
		return nil
	}
	units = append(units, unit{se: &se, typed: res.Nodes, deps: deps})
	c, err := compile(units, &reg, globals, newShapeTable(reg.Labels()), &limit{}, opt)
	if err != nil {
		t.Fatalf("compile %q: %v", source, err)
	}
	return c
}

func TestCompile(t *testing.T) {
	tests := []struct {
		source, core string
		top          int
	}{
		{`1 + 2 * 3`, `(+ 1 (* 2 3))`, 0},
		// Pipes are calls, builtins are constants.
		{`[1] |> list/length`, `(list/length [1])`, 0},
		{`list/length <| [1]`, `(list/length [1])`, 0},
		// Where-bindings take slots in the frame, in evaluation order. A slot
		// is reused once what it holds is dead: read for the last time.
		{`a + b ; a = 1 ; b = a`, `((+ @0 @1) ; >0 1 ; >1 @0)`, 2},
		{`b ; b = a ; a = 1`, `(@0 ; >0 1 ; >0 @0)`, 1},
		// A function has its own frame; the outer one is one out.
		{`list/map f [2] ; f = x -> x + n ; n = 1`,
			`((list/map @0 [2]) ; >0 1 ; >0 (fn/1 [@0] ^n&0 home=f | >0 -> (+ @0 &0)))`, 1},
		// A recursive function captures itself once it is made.
		{`f ; f = | 0 -> 1 | n -> n * f (n - 1)`,
			`(@0 ; >0 new ; >0 (fill @0 (fn/1 [@0] ^f&0 home=f | 0 -> 1 | >0 -> (* @0 (&0! (- @0 1))))))`, 1},
		// Mutually recursive ones capture each other.
		{`even ; even = | 0 -> #t | n -> odd (n - 1) ; odd = | 0 -> #f | n -> even (n - 1)`,
			`(@0 ; >0 new ; >1 new ; >0 (fill @0 (fn/1 [@1] ^odd&0 home=even | 0 -> #t | >0 -> (&0! (- @0 1)))) ; >1 (fill @1 (fn/1 [@0] ^even&0 home=odd | 0 -> #f | >0 -> (&0! (- @0 1)))))`, 2},
		// A recursive function's closure is made before its where, whose
		// closures may capture it.
		{`f ; f = (x -> g x ; g = y -> f y)`,
			`(@0 ; >0 new ; >0 ((fill @0 (fn/1 [@1, @0] ^g&0 | >0 -> (match @0 | >0 -> (&1! @0)))) ; >1 (fn/1 [@0] ^f&0 home=g | >0 -> (&0! @0))))`, 2},
		// A where in a function body takes slots in the function's frame,
		// here its parameter's, once read.
		{`x -> (y ; y = x)`, `(fn/1 | >0 -> (@0 ; >0 @0))`, 0},
		// The arms of a match share slots; the frame is the largest arm.
		{`| #a x -> x | #b { p = y, q = z } -> y + z`,
			`(fn/2 | (#a >0) -> @0 | (#b { p = >0, q = >1 }) -> (+ @0 @1))`, 0},
		// A where in an arm takes slots that the arm's names leave; the next
		// arm reuses them.
		{`| #a x -> (y ; y = x) | #b z -> z`,
			`(fn/1 | (#a >0) -> (@0 ; >0 @0) | (#b >0) -> @0)`, 0},
		// An inner function's free names are captured by the outer one too,
		// for it to capture them from; names bound inside it are not.
		{`(a -> (g ; g = b -> a + b + n)) ; n = 1`,
			`((fn/1 [@0] ^n&0 | >0 -> (@0 ; >0 (fn/1 [@0, &0] ^a&0 ^n&1 home=g | >0 -> (+ (+ &0 @0) &1)))) ; >0 1)`, 1},
		// A chain of lambdas is one function of all their arguments.
		{`(a -> b -> a + b + n) ; n = 1`,
			`((fn/2 [@0] ^n&0 | >0 -> >1 -> (+ (+ @0 @1) &0)) ; >0 1)`, 1},
		// A parameter shadows a where-binding.
		{`(x -> x) ; x = 1`, `((fn/1 | >0 -> @0) ; >0 1)`, 1},
		// Composition.
		{`f >> g ; f = x -> x ; g = x -> x`,
			`((>> @0 @1) ; >0 (fn/1 home=f | >0 -> @0) ; >1 (fn/1 home=g | >0 -> @0))`, 2},
		{`g << f ; f = x -> x ; g = x -> x`,
			`((>> @0 @1) ; >0 (fn/1 home=f | >0 -> @0) ; >1 (fn/1 home=g | >0 -> @0))`, 2},
		// Builtins are free names too.
		{`xs -> list/map (x -> x) xs`,
			`(fn/1 ^list/map | >0 -> (list/map (fn/1 | >0 -> @0) @0))`, 0},
		// Patterns.
		{`| [] -> 0 | [a, _] -> a | h >+ t -> h | i +< l -> l`,
			`(fn/2 | [] -> 0 | [>0, _] -> @0 | (>+ >0 >1) -> @0 | (+< >0 >1) -> @1)`, 0},
		// A function of more than one argument keeps them in its first
		// slots, where names bind them.
		{`| #a -> n -> 0 | _ -> { x = x } -> x`, `(fn/3 | #a -> >1 -> 0 | _ -> { x = >2 } -> @2)`, 0},
		// The patterns of every arm read them, but an arm's body keeps only
		// the ones it names.
		{`| #a -> b -> (c ; c = b) | _ -> _ -> 0`, `(fn/2 | #a -> >1 -> (@0 ; >0 @1) | _ -> _ -> 0)`, 0},
		{`| [a] ++ r -> a | r ++ [a] -> a | _ -> 0`,
			`(fn/2 | (++ [>0] >1) -> @0 | (++ >0 [>1]) -> @1 | _ -> 0)`, 0},
		{`| { ..r, a = x } -> x`, `(fn/2 | { a = >0 ..>1 } -> @0)`, 0},
		// A function literal of one argument applied directly is a match in
		// the current frame, without a closure or a frame of its own.
		{`x -> x |> | #a y -> y | #b -> 0`, `(fn/1 | >0 -> (match @0 | (#a >0) -> @0 | #b -> 0))`, 0},
		{`1 |> y -> y`, `(match 1 | >0 -> @0)`, 1},
		// Its arms share slots, and so does what follows it, since closures
		// made in an arm copy what they capture.
		{`x -> [(x |> | #a y -> y | _ -> 0), (x |> z -> 1)]`,
			`(fn/2 | >0 -> [(match @0 | (#a >1) -> @1 | _ -> 0), (match @0 | >0 -> 1)])`, 0},
		{`x -> [(x |> | y -> (z -> y)), (x |> | w -> (v -> w))]`,
			`(fn/2 | >0 -> [(match @0 | >1 -> (fn/1 [@1] ^y&0 | >0 -> &0)), (match @0 | >0 -> (fn/1 [@0] ^w&0 | >0 -> &0))])`, 0},
		// So does what follows a where-group in a function.
		{`x -> [(a ; a = x), (b ; b = x)]`, `(fn/2 | >0 -> [(@1 ; >1 @0), (@0 ; >0 @0)])`, 0},
		// But not the arguments that an inlined call puts in slots before
		// computing the next.
		{`x -> f (g x) (g x) ; f = a -> b -> a + b ; g = y -> y + 1`,
			`((fn/4 [@0, @1] ^f&0 ^g&1 ^g&1 | >0 -> (match@1 (match @0 | >3 -> (+ @3 1)) (match @0 | >0 -> (+ @0 1)) | >1 -> >2 -> (+ @1 @2))) ; >0 (fn/2 home=f | >0 -> >1 -> (+ @0 @1)) ; >1 (fn/1 home=g | >0 -> (+ @0 1)))`, 2},
		{`1 |> y -> (g ; g = z -> y + z)`,
			`(match 1 | >0 -> (@0 ; >0 (fn/1 [@0] ^y&0 home=g | >0 -> (+ &0 @0))))`, 1},
		// A function of more arguments is still called.
		{`1 |> | a -> b -> a`, `((fn/2 | >0 -> >1 -> @0) 1)`, 0},
		// A call to a small where-bound function of one argument is a match
		// too, whose body sees the names where the function is bound. The
		// caller still captures the function, which its code prints with.
		{`1 |> n -> f 2 ; f = x -> x + n ; n = 10`,
			`((match 1 | >1 -> (match 2 | >1 -> (+ @1 @0))) ; >0 10 ; >1 (fn/1 [@0] ^n&0 home=f | >0 -> (+ @0 &0)))`, 2},
		{`y -> f y ; f = x -> g x + 1 ; g = x -> x + k ; k = 3`,
			`((fn/1 [@1, @0] ^f&0 | >0 -> (match @0 | >0 -> (+ (match @0 | >0 -> (+ @0 &1)) 1))) ; >0 3 ; >1 (fn/1 [@0] ^k&0 home=g | >0 -> (+ @0 &0)) ; >1 (fn/1 [@1, @0] ^g&0 home=f | >0 -> (+ (match @0 | >0 -> (+ @0 &1)) 1)))`, 2},
		// One of more arguments puts them in slots of their own, as in its
		// frame, but only if the call passes all of them.
		{`f 1 2 ; f = a -> b -> a + b + n ; n = 10`,
			`((match@1 1 2 | >1 -> >2 -> (+ (+ @1 @2) @0)) ; >0 10 ; >1 (fn/2 [@0] ^n&0 home=f | >0 -> >1 -> (+ (+ @0 @1) &0)))`, 3},
		{`g 1 2 ; g = | 1 -> b -> b | a -> _ -> a`,
			`((match@0 1 2 | 1 -> >1 -> @1 | >0 -> _ -> @0) ; >0 (fn/2 home=g | 1 -> >1 -> @1 | >0 -> _ -> @0))`, 2},
		{`f 1 ; f = a -> b -> a + b`, `((@0 1) ; >0 (fn/2 home=f | >0 -> >1 -> (+ @0 @1)))`, 1},
		// A large one only if nothing else refers to it.
		{`f 1 + f 2 ; f = | 0 -> 0 | 1 -> 1 | 2 -> 2 | 3 -> 3 | 4 -> 4 | 5 -> 5 | 6 -> 6 | 7 -> 7 | 8 -> 8 | 9 -> 9 | 10 -> 10 | 11 -> 11 | 12 -> 12 | 13 -> 13 | 14 -> 14 | 15 -> 15 | 16 -> 16 | 17 -> 17 | 18 -> 18 | 19 -> 19 | _ -> 20`,
			`((+ (@0! 1) (@0! 2)) ; >0 (fn/0 home=f | 0 -> 0 | 1 -> 1 | 2 -> 2 | 3 -> 3 | 4 -> 4 | 5 -> 5 | 6 -> 6 | 7 -> 7 | 8 -> 8 | 9 -> 9 | 10 -> 10 | 11 -> 11 | 12 -> 12 | 13 -> 13 | 14 -> 14 | 15 -> 15 | 16 -> 16 | 17 -> 17 | 18 -> 18 | 19 -> 19 | _ -> 20))`, 1},
		{`f 1 ; f = | 0 -> 0 | 1 -> 1 | 2 -> 2 | 3 -> 3 | 4 -> 4 | 5 -> 5 | 6 -> 6 | 7 -> 7 | 8 -> 8 | 9 -> 9 | 10 -> 10 | 11 -> 11 | 12 -> 12 | 13 -> 13 | 14 -> 14 | 15 -> 15 | 16 -> 16 | 17 -> 17 | 18 -> 18 | 19 -> 19 | _ -> 20`,
			`((match 1 | 0 -> 0 | 1 -> 1 | 2 -> 2 | 3 -> 3 | 4 -> 4 | 5 -> 5 | 6 -> 6 | 7 -> 7 | 8 -> 8 | 9 -> 9 | 10 -> 10 | 11 -> 11 | 12 -> 12 | 13 -> 13 | 14 -> 14 | 15 -> 15 | 16 -> 16 | 17 -> 17 | 18 -> 18 | 19 -> 19 | _ -> 20) ; >0 (fn/0 home=f | 0 -> 0 | 1 -> 1 | 2 -> 2 | 3 -> 3 | 4 -> 4 | 5 -> 5 | 6 -> 6 | 7 -> 7 | 8 -> 8 | 9 -> 9 | 10 -> 10 | 11 -> 11 | 12 -> 12 | 13 -> 13 | 14 -> 14 | 15 -> 15 | 16 -> 16 | 17 -> 17 | 18 -> 18 | 19 -> 19 | _ -> 20))`, 1},
		// Values.
		// On records of a closed type, fields are at static indices.
		{`{ ..r, a = 1 }.a ; r = { a = 2 }`, `({ a[0] = 1 ..@0 }.a[0] ; >0 { a = 2 })`, 1},
		{`{ a = 1, b = 2, c = 3 } |> | { ..r, b = x } -> x + r.c`,
			`(match { a = 1, b = 2, c = 3 } | { b[1] = >0 ..>1 } -> (+ @0 @1.c[1]))`, 2},
		// Otherwise, they are looked up by label.
		{`r -> { ..r, a = 1 }.a`, `(fn/1 | >0 -> { a = 1 ..@0 }.a)`, 0},
		{`| { ..r, b = x } -> x + r.c`, `(fn/2 | { b = >0 ..>1 } -> (+ @0 @1.c))`, 0},
		// The scraps it refers to are bindings around it.
		{`$"lib.scrap"`, `(@0 ; >0 0)`, 1},
		{`$"a.scrap" + $"b.scrap"`, `((+ @0 @1) ; >0 0 ; >1 0)`, 2},
		// A function captures them.
		{`x -> x + $"lib.scrap"`, `((fn/1 [@0] | >0 -> (+ @0 &0)) ; >0 0)`, 1},
		{`#a (#b ())`, `(#a (#b ()))`, 0},
		{`"a" ++ "b"`, `(++text "a" "b")`, 0},
		{`[1] ++ [2]`, `(++ [1] [2])`, 0},
		{`1.0 * 2.0`, `(*float 1.0 2.0)`, 0},
		{`~~aGk= ++ ~~aGk=`, `(++bytes ~~aGk= ~~aGk=)`, 0},
		{`~00 >+ ~~aGk= +< ~21`, `(>+bytes ~00 (+<bytes ~~aGk= ~21))`, 0},
		{`| ~~ -> 0 | h >+ _ -> 1 | ~00 >+ t +< ~01 -> 2`,
			`(fn/1 | ~~ -> 0 | (>+bytes >0 _) -> 1 | (>+bytes ~00 (+<bytes >0 ~01)) -> 2)`, 0},
	}
	for _, tt := range tests {
		c := compileString(t, tt.source, true)
		if c == nil {
			continue
		}
		var s strings.Builder
		c.dump(&s, c.root)
		if s.String() != tt.core {
			t.Errorf("%s\n got: %s\nwant: %s", tt.source, s.String(), tt.core)
		}
		if c.top != tt.top {
			t.Errorf("%s: top frame has %d slots, want %d", tt.source, c.top, tt.top)
		}
	}
}

// TestLower compares cores in the notation with variables, as lowering
// makes them, before optimisation and allocation.
func TestLower(t *testing.T) {
	tests := []struct{ source, core string }{
		// Where-bindings are variables, in evaluation order.
		{`a + b ; a = 1 ; b = a`,
			`((+ a b) ; >a 1 ; >b a)`},
		// A lambda's free names are variables of the frames around it.
		{`list/map f [2] ; f = x -> x + n ; n = 1`,
			`((list/map f [2]) ; >n 1 ; >f (fn ^n home=f | >x -> (+ x n)))`},
		// A recursive function's closure is made, then filled in.
		{`f ; f = | 0 -> 1 | n -> n * f (n - 1)`,
			`(f ; >f new ; >f (fill f (fn ^f home=f | 0 -> 1 | >n -> (* n (f (- n 1))))))`},
		{`(a -> (g ; g = b -> a + b + n)) ; n = 1`,
			`((fn ^n | >a -> (g ; >g (fn ^a ^n home=g | >b -> (+ (+ a b) n)))) ; >n 1)`},
		// Names bind arguments of a function of more than one.
		{`| #a -> n -> 0 | _ -> { x = x } -> x`,
			`(fn | #a -> >n -> 0 | _ -> { x = >x } -> x)`},
		// Calls are calls, even of function literals and of where-bound
		// functions: lowering makes no choices that optimisation makes.
		{`x -> x |> | #a y -> y | #b -> 0`,
			`(fn | >x -> ((fn | (#a >y) -> y | #b -> 0) x))`},
		{`x -> f (g x) (g x) ; f = a -> b -> a + b ; g = y -> y + 1`,
			`((fn ^f ^g ^g | >x -> (f (g x) (g x))) ; >f (fn home=f | >a -> >b -> (+ a b)) ; >g (fn home=g | >y -> (+ y 1)))`},
		// A scrap's value is a variable of the top level.
		{`x -> x + $"lib.scrap"`,
			`((fn | >x -> (+ x $0)) ; >$0 0)`},
		{`| { ..r, a = x } -> x`,
			`(fn | { a = >x ..>r } -> x)`},
	}
	for _, tt := range tests {
		c := compileString(t, tt.source, false)
		if c == nil {
			continue
		}
		var s strings.Builder
		c.dumpVars(&s, c.root)
		if s.String() != tt.core {
			t.Errorf("%s\n got: %s\nwant: %s", tt.source, s.String(), tt.core)
		}
	}
}

// TestInline compares cores in the notation with variables, as inlining
// makes them, before allocation.
func TestInline(t *testing.T) {
	tests := []struct{ source, core string }{
		// A function literal applied to all its arguments is a match.
		{`x -> x |> | #a y -> y | #b -> 0`,
			`(fn | >x -> (match x | (#a >y) -> y | #b -> 0))`},
		{`(a -> b -> a + b) 1 2`,
			`(match 1 2 | >a -> >b -> (+ a b))`},
		// A call of a small function that isn't recursive is a match of a
		// copy of its arms, with fresh names, and names the function it calls,
		// which the lambda it is in captures, to print with.
		{`x -> f (g x) (g x) ; f = a -> b -> a + b ; g = y -> y + 1`,
			`((fn ^f ^g ^g | >x -> (inline f: (inline g: x | >y'1 -> (+ y'1 1)) (inline g: x | >y'2 -> (+ y'2 1)) | >a'1 -> >b'1 -> (+ a'1 b'1))) ; >f (fn home=f | >a -> >b -> (+ a b)) ; >g (fn home=g | >y -> (+ y 1)))`},
		// The copy refers to what the function does, which the call may
		// shadow.
		{`1 |> n -> f 2 ; f = x -> x + n ; n = 10`,
			`((match 1 | >n'1 -> (inline f: 2 | >x'1 -> (+ x'1 n))) ; >n 10 ; >f (fn ^n home=f | >x -> (+ x n)))`},
		// A function is known through the fields of record literals, and the
		// bodies of where-groups, whose names are written before the call.
		{`r.f 1 ; r = { f = x -> x + 1 }`,
			`((inline r: 1 | >x'1 -> (+ x'1 1)) ; >r { f = (fn | >x -> (+ x 1)) })`},
		{`f 1 ; f = (g ; g = x -> x + k ; k = 2)`,
			`((inline f: 1 | >x'1 -> (+ x'1 k)) ; >f (g ; >k 2 ; >g (fn ^k home=g | >x -> (+ x k))))`},
		{`y -> (f 1 ; f = x -> x + y)`,
			`(fn | >y -> ((inline f: 1 | >x'1 -> (+ x'1 y)) ; >f (fn ^y home=f | >x -> (+ x y))))`},
		// Calls of known functions that aren't inlined, as recursive or large
		// ones, are known calls.
		{`f ; f = | 0 -> 1 | n -> n * f (n - 1)`,
			`(f ; >f new ; >f (fill f (fn ^f home=f | 0 -> 1 | >n -> (* n (f! (- n 1))))))`},
		{`f ; f = (x -> g x ; g = y -> f y)`,
			`(f ; >f new ; >f ((fill f (fn ^g | >x -> (inline g: x | >y'1 -> (f! y'1)))) ; >g (fn ^f home=g | >y -> (f! y))))`},
		{`f 1 + f 2 ; f = | 0 -> 0 | 1 -> 1 | 2 -> 2 | 3 -> 3 | 4 -> 4 | 5 -> 5 | 6 -> 6 | 7 -> 7 | 8 -> 8 | 9 -> 9 | 10 -> 10 | 11 -> 11 | 12 -> 12 | 13 -> 13 | 14 -> 14 | 15 -> 15 | 16 -> 16 | 17 -> 17 | 18 -> 18 | 19 -> 19 | _ -> 20`,
			`((+ (f! 1) (f! 2)) ; >f (fn home=f | 0 -> 0 | 1 -> 1 | 2 -> 2 | 3 -> 3 | 4 -> 4 | 5 -> 5 | 6 -> 6 | 7 -> 7 | 8 -> 8 | 9 -> 9 | 10 -> 10 | 11 -> 11 | 12 -> 12 | 13 -> 13 | 14 -> 14 | 15 -> 15 | 16 -> 16 | 17 -> 17 | 18 -> 18 | 19 -> 19 | _ -> 20))`},
	}
	for _, tt := range tests {
		c := compileString(t, tt.source, true)
		if c == nil {
			continue
		}
		var s strings.Builder
		c.dumpVars(&s, c.root)
		if s.String() != tt.core {
			t.Errorf("%s\n got: %s\nwant: %s", tt.source, s.String(), tt.core)
		}
	}
}

// A builtin is one constant, however often it is referred to.
func TestCompileBuiltinsOnce(t *testing.T) {
	c := compileString(t, `list/map f (list/map f []) ; f = x -> x`, true)
	if len(c.consts) != 1 {
		t.Errorf("got consts %v, want only list/map", c.consts)
	}
}

// The free type names of annotations and sort bindings, for printing.
func TestCompileTypes(t *testing.T) {
	c := compileString(t, `f
; f : a => t a -> int = _ -> 1
; t : type -> type = a => [#x a, #y (t a), #z u]
; u : type = { n : int }`, true)
	want := map[string]string{
		"f": " ^t: ^int",
		"t": " ^type ^type ^t: ^u:",
		"u": " ^type ^int",
	}
	for _, b := range c.binders {
		var s strings.Builder
		dumper{c, &s, false}.uses(b.types)
		if s.String() != want[b.name] {
			t.Errorf("%s: got%q, want%q", b.name, s.String(), want[b.name])
		}
	}
}

func TestCompileErrors(t *testing.T) {
	tests := []struct{ source, err string }{
		{`| [a, a] -> a`, "cannot bind 'a' twice"},
		{`| 1.0 -> 1`, "cannot match on floats"},
		{`nope`, "unknown variable 'nope'"},
		{`| a + b -> a`, "unsupported pattern"},
	}
	for _, tt := range tests {
		se, err := parser.ParseExpr(tt.source)
		if err != nil {
			t.Fatal(err)
		}
		var reg types.Registry
		_, globals := bindBuiltIns(&reg)
		_, err = compile([]unit{{se: &se}}, nil, globals, newShapeTable(reg.Labels()), &limit{}, true)
		if err == nil || !strings.Contains(err.Error(), tt.err) {
			t.Errorf("%s: got %v, want %q", tt.source, err, tt.err)
		}
	}
}
