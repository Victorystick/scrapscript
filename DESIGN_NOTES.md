# Design notes

These are decisions from design discussions that aren't in SPEC.md yet, and
the questions deferred. Once a decision is written into the spec, the spec
decides it and the note here goes. The language's goals and principles are at
the top of SPEC.md.

## Surface additions

Each is to be specified in SPEC.md and implemented in a change of its own,
with the tutorial.

- **Keywords.** A construct gets a keyword only if it can't be a function.
  Keywords are reserved only in expressions: labels stay free (record fields,
  `.then`, type records such as `{ then : text -> reply }`). Punning makes a
  label a variable, so `{ then }` in a literal, pattern or destructuring
  binding must be written `{ then = t }`, and pattern binders can't be
  keywords. `eval/testdata/expr.scrap` defines a function `then`, to rename.
- **`and` and `or`** short-circuit, and desugar to `Match` on `#true` /
  `#false`. `not` stays a function.
- **`if c then a else b`**, with `else` required. Multi-way conditionals use
  `else if` chains. It desugars to `Match`.
- **Guards** use `if` at the end of an arm, after all its patterns:

  ```
  ; strip : list text -> list text -> [#some (list text), #none] =
      | []      -> rest               -> #some rest
      | c >+ cs -> d >+ ds if same c d -> strip cs ds
      | _       -> _                  -> #none
  ```

  A pattern-less arm, `| if c -> e`, is allowed in a match that has columns,
  and stands for `_` in every column. There is no zero-column conditional.
  A guarded arm doesn't count towards exhaustiveness. A guard or an `if`
  condition must parenthesise any lambda in it. Guards need the core's
  `Match` to fall through to the next arm when a guard fails, which touches
  `opMatch`, so benchmark it. Decision trees for many arms are a later
  optimisation.
- **Unary minus.** A `-` directly attached to an atom or field access negates
  it: `-x`, `-r.a`, `-(a + b)`, and `f -x` means `f (-x)`, as `f -1` does. A
  negated operand directly before `^` is a syntax error: write `(-x) ^ 2` or
  `-(x ^ 2)`, as in JavaScript. Negation is int-only until floats are
  decided.

## Diagnostics

- When an unbound NAME such as `a-b` splits into bound parts, suggest
  `a - b`. Suggest close names for typos too, like `list/mpa`.
- Error recovery in the parser isn't required. Revisit it if an editor or a
  language server needs a tree for broken code.

## An embeddable runtime

The goal behind principle 6: pure policies, written by people other than
the host's authors, run from hosts in several languages (Go and Python to
begin with). A Go library embeds poorly elsewhere: every process carries a
Go runtime, only one per process, with cgo's rules at the boundary, and
Go's WebAssembly is megabytes. Direction, not yet planned:

- **Go stays the reference implementation**: spec, checker, printer,
  tooling and tests. Scripts for other runtimes are checked and compiled
  ahead of time (SPEC.md section 13), and the compiled form is a cache
  (9.1.1), not the `core` scheme, which is defined on lowering's output.
- **A small native runtime** loads the compiled core, which carries source
  and spans so that closures still print. It is an interpreter rather than
  generated code, so hosts need no compiler, and it exposes a C ABI and a
  WebAssembly build. Rust (Python bindings) or Zig (small libraries,
  allocators as parameters) are the candidates.
- **Memory follows SPEC.md section 13's call shapes.** The runtime takes
  an allocator from its host:
  - a scoped call allocates in an arena, freed or reset when the host
    releases the call, which also makes memory limits exact;
  - a retained call allocates each step in an arena too, used as a nursery:
    when the step ends, what the host keeps is copied into a longer-lived
    heap, apart from what is in it already. Immutability means older values
    never point to newer ones, so this needs no write barrier;
  - a step that updates the state in place logs each write into a value
    older than the step, which only the state can be, and undoes them in
    reverse when the step fails, so that the platform keeps the old state
    (SPEC.md section 13); frees of the old state's values wait until the
    step succeeds. Rolling back then costs as much as the writes, where
    copying the state first would cost as much as the state;
  - that heap, and long computations within one call, use reference
    counting. Cycles arise only within a recursive component of functions,
    which can share one allocation (measured over the repository's programs,
    December 2026). A where-clause around a recursive function's lambda can
    tie data into the cycle, `f = (| 0 -> 0 | n -> r.k (n - 1) ; r = { k
    = m -> f m })`. Only tests do so, and its printed form, one group,
    doesn't check (`brokenRoundTrips`), so forbidding it is a candidate.
- **Measured in Go first.** Copies that reuse could avoid are 7-10% of the
  bytes that AccessLog and AccessLogLib allocate, and collection costs 1-3%
  of their CPU against 9-24% for allocation. COMPILE_PLAN.md's step 7 and
  its growing lists address the copies within Go. Compare the native
  runtime with the Go evaluator interpreter to interpreter, over the same
  compiled core, and its allocators with each other within it, where memory
  management is then the only difference.

## Deferred

- **Reliability (SPEC principle 5):**
  - Resource limits. Proposal: where evaluation finishes, the result is the
    same everywhere, and running out of time, stack or memory is reported as
    exactly that. Decided: the limits themselves are the host's to set, not
    the language's (SPEC.md section 13, lifetimes). How much memory a
    program needs depends on how its host allocates (an arena holds all
    that a call allocated, a collector only what is live) and on
    optimisation, so a program may fit under one host and not another.
  - Integer overflow: wrap (as now), fail at runtime, or use arbitrary
    precision. Measure before choosing. COMPILE_PLAN.md's printer argument
    relies on `+` wrapping, and so associating.
  - Whether the spec should list every runtime failure (holes, division by
    zero, perhaps overflow, resource limits, platform failures).
- **"Libraries are never inlined"** (section 10, rule 6). This relates to
  self-contained values, which inlining dependencies would give.
- **Floats:**
  - separate operators or named functions, given that erased types rule out
    overloading `+`;
  - float negation;
  - requiring each operation to be rounded on its own. Go may fuse
    `a * b + c` on arm64, ppc64 and s390x, so the implementation must
    prevent that with explicit `float64(…)` conversions.
- Precedence of `and` and `or`, against comparisons and pipes, and how far
  `if … else e` extends: whether `if c then a else b |> f` pipes only `b`,
  as a lambda's body extends to the right.
- How exactly guards change the core's `Match`.
- Hashing: whether published source must be canonically formatted. Leave it
  until identity moves to a core format, if it ever does.
- A store protocol, as an optional substandard outside the language spec.
