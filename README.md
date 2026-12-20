# GoRefactor

GoRefactor is an MCP (Model Context Protocol) server that provides safe, automated refactoring tools for Go code. It integrates with AI assistants like Claude to enable intelligent code transformations with comprehensive safety checks.

## Installation

```bash
git clone https://github.com/mamaar/gorefactor.git
cd gorefactor

# Build the MCP server
make build

# Or install to GOPATH/bin
make install
```

## Configuration

Add GoRefactor to your MCP client configuration. For Claude Code, add to your settings:

```json
{
  "mcpServers": {
    "gorefactor": {
      "command": "gorefactor-mcp"
    }
  }
}
```

The server communicates over stdio using the MCP protocol.

A change to `go.mod`, `go.sum` or the `go.work` in force loads the workspace again before the next tool call.

The types of dependencies come from the Go build cache. The first load after a Go upgrade, a dependency update or
`go clean -cache` has to compile them, which can take some seconds.

## Language server

`gorefactor-lsp` answers completion, signature help, go to definition, go to type definition, go to implementations, find
references, hover, call hierarchy, type hierarchy, document symbols, workspace symbols, document highlights, folding and
selection ranges, document links, inlay hints, semantic tokens, diagnostics, quick fixes, refactorings, rename, formatting and
organizing imports over the Language Server Protocol on stdio, for editors and viewers. It also checks, formats and tidies
[`go.mod` and `go.work`](#gomod-and-gowork).

- Files with syntax errors and test files with missing imports are searched too. The refactoring tools leave both out.
- References to a method include the ones made through an interface it satisfies, and those to an interface method
  include its implementations. An interface declared outside the modules counts only in the method's own package.
- Every module at and below the folder is loaded, each with its own dependencies, or else the one around it. A nested
  module is searched with the rest. Without a `go.mod` in any of these places little can be resolved. A folder below
  that cannot be read is passed over; the refactoring tools refuse to load with one.
- Implementations of an interface are the types in the modules that satisfy it, interfaces included; those of any other
  type are the interfaces it satisfies, from the modules and from packages they import directly or whose types they
  mention. At a method they are the methods. A generic interface is not matched against its instantiations, and function
  values are not matched by signature. Type hierarchy lists the same, a step at a time in either direction.
- Call hierarchy counts calls, not other uses such as function values; those in closures belong to the enclosing
  function, and a package-level variable initializer that calls is listed as `init`. Incoming calls of a method include
  those through an interface it satisfies, and an outgoing call through an interface is one of the interface method.
- Hover shows the declaration, a constant's value, the doc comment and, for exported symbols outside the modules, a
  pkg.go.dev link; as Markdown if the client shows it, else as plain text.
- The name in a package clause stands for the package: its definition is the clause that documents it, and its
  references are all its clauses and the imports of it.
- Document symbols nest fields and interface methods under their type, and name a method `(Receiver).Name`. They are
  read from the syntax, so files that do not type-check or parse are outlined too.
- Workspace symbols hold the letters of the query in order, whatever their case: exact names first, then prefixes, then
  word starts (`rs` for `ReadStream`), then the rest, at most 100. A field or method is named `Type.Name` and matched by
  its own name unless the query has a dot. Files that build constraints leave out are searched; dependencies are not.
- [Completion](#completion) works on code as it is typed.
- [Signature help and display](#signature-help-and-display) are what an editor draws around the code.
- Definitions can be followed from inside the standard library and dependencies. Their own uses are not listed as references.
- [Diagnostics](#diagnostics) are compiler errors, `go vet` findings and gorefactor's own findings.
- [Formatting and imports](#formatting-and-imports) are `gofmt` and what gopls does on save.

It serves every workspace folder, and follows `workspace/didChangeWorkspaceFolders`. Without a folder it serves the
module around the first file opened. Requests are answered concurrently, each for the text as it was when sent, and can
be cancelled. A request sent after an edit waits for those still running to finish.

It answers for the text of open documents, saved or not. For edits to other files it asks the client to watch `.go`,
`go.mod`, `go.sum` and `go.work` files, and the creation and deletion of anything else, or else watches the folders
itself. Either way a folder that is removed, renamed or moved takes its packages with it. The `go.mod`, `go.sum` and
`go.work` closest above a folder are followed too. Files that no package includes,
such as those tagged `//go:build ignore`, are not answered for. References are searched under the host's build
configuration, or that of the file asked from if the host's leaves it out.

An edit in a module that another one builds against is taken in by checking the edited packages and their importers
again. The other module is loaded anew only when the edit changes which files and imports there are to list.

### Completion

`textDocument/completion` offers names in scope, fields and methods after a dot (promoted ones too), what a package
declares, the fields a struct literal has not set, keywords, labels, import paths, package clauses, packages that are
not imported yet and a `func` literal where a function is wanted and its types can be written, with the one import that
takes. Nothing is offered in comments, strings and numbers,
or where a new name is being declared.

- The file need not parse: the rest of the statement is closed and unfinished parts elsewhere are passed over, as for
  lookups and outlines. Diagnostics, quick fixes, rename and organizing imports never see the repaired text.
- Names that start with what was typed come before those that only hold its letters. Then what fits the expected type or
  the syntax, what is named like what it goes into, what the file and package already select from the same operand, and
  how near it is declared. The order is given in `sortText`. A list is cut at 100 and then marked incomplete.
- Calls get placeholders for their parameters only if the client takes snippets. With `insertReplaceSupport` the client
  chooses whether to replace the rest of the name it is in.
- A package that is not imported brings the edit that imports it in `additionalTextEdits`. It is the one organizing
  imports would add, or else each that the name can stand for is offered, its path in the detail.
- `completionItem/resolve` adds the doc comment.

### Signature help and display

- Signature help shows the innermost call around the cursor, finished or not, or the function named at the cursor, with
  the parameter being written. In a string it answers only when asked for, not while typing.
- Document highlights mark the other uses of a name in the file, assignments as writes. At `func`, `return` or a result
  they mark the exits of the function; at a format verb or its argument, both; at `for`, `switch`, `break` or `continue` the statement and what leaves it.
- Folding covers blocks, bracketed lists, cases, comments and raw strings, whole lines only if the client wants that.
  Selection ranges are the syntax around the cursor.
- Document links lead from imports to pkg.go.dev, at the version `go.mod` requires, and from `http` addresses and
  `owner/repo#1` in comments and strings. Imports that `GOPRIVATE` matches are not linked.
- Inlay hints are off until the `hints` setting of gopls turns them on: `assignVariableTypes`,
  `compositeLiteralFields`, `compositeLiteralTypes`, `constantValues`, `functionTypeParameters`, `ignoredError`,
  `parameterNames` and `rangeVariableTypes`. They are read from `initializationOptions`, and from the client's `gopls`
  settings through `workspace/configuration` or `workspace/didChangeConfiguration`.
- Semantic tokens use gopls's kinds and modifiers, those of them that the client names.
- All but selection ranges are answered with `ContentModified` when an edit of the document overtakes them.

### Formatting and imports

`textDocument/formatting` is `gofmt`. `textDocument/rangeFormatting` makes those of its changes that reach into the
selected lines, and none when these alone would not be formatted as the whole file is, as with imports that move.

The code action `source.organizeImports` removes the imports the file does not use, adds those it lacks and groups them
as the MCP tool `touch` does. A file that is gofmt'ed stays so, and one with CRLF line ends keeps them, here as in
formatting, completion and quick fixes. A file with a syntax error and a generated file get no
edits.

- An import is kept when its package cannot be read, as a module that is not downloaded, and so are blank, dot and `C`
  imports. A comment on the line of a removed import goes with it.
- A name is imported when something is selected from it that neither the file nor its package declares, from a package
  that has every name selected. `go.mod` is never changed and nothing is downloaded.
- What the other files of the folder import under that name, tests and every build configuration included, is taken
  first, and else what the other files of the module do. When two such packages have the names, or one of the imports
  cannot be read, none is added.
- A name that nothing imports is looked for in the module and its `go.work`, else the standard library, else the modules
  `go.mod` requires directly, else indirectly. With two packages of one rank none is added, as for `rand.Read` or
  `template.New`. A requirement that is not downloaded could hold the package meant, so nothing below its rank is added.
- A later version of a standard package, as `encoding/json/v2`, is taken only for what the first lacks, and no package
  newer than the module's `go` line.
- Without a `go.mod` only the standard library is added.

### Quick fixes

`textDocument/codeAction` answers `quickfix` for the findings at the range, and `source.fixAll` for the file when
`context.only` asks for it or for `source`, with the fixes the `go vet` passes and gorefactor's analyzers suggest. Both are worked out anew from the text as it is, and give
document versions to a client that takes `documentChanges`. A request that a change overtakes, or whose file changed
on disk without notice, is answered with `ContentModified`.

- Every fix is type-checked first, as `run_go_fix` does: one that would not compile is not offered. Imports it leaves
  unused are removed, and a file that is gofmt'ed stays so.
- `source.fixAll` takes `adjacentliterals`, `booleanbranch`, `boolsimplify`, `composites`, `deepifelse`, `earlyreturn`,
  `ifinit`, `receivername` and `switchchain`. A fix that overlaps another is left for the next run, and so is a finding
  with several fixes to choose from.
- The other fixes are offered one at a time only, as they change what the code does (`ctxbackground`, `errmsgstyle`,
  `errorwrap`, `hostport`, `sigchanyzer`, `sortslice`, `stringintconv`, `timeformat`) or delete or rename what may
  still be needed (`assign`, `unreachable`, `writeonly`, `unusedparam`).
- `unusedparam`'s fix is offered once the file has been saved, as its finding is.
- Generated files get none, and neither does a package with a syntax error.

### Refactoring actions

`textDocument/codeAction` also offers the refactorings below. The syntax of the package's files decides what is offered,
leaving out what the planner is sure to refuse; the plan is made when the action is resolved, on the same strict
workspaces as rename and with unsaved text, and a refusal says why. A client that cannot resolve actions gets the edit
with the action, only for the kinds it asks for by name (and for the repairs of errors), and only what is not refused.
A client with `disabledSupport` also gets `refactor.extract.function` in a function body where it cannot be run, such as
at a cursor, as a disabled action that says why.

An edit may create, rename and delete files. The server sends `{"kind":"create","uri":…}` and
`{"kind":"rename","oldUri":…,"newUri":…}` before the edits of `documentChanges`, those of a moved file under its new URI,
and `{"kind":"delete","uri":…}` after them, only to a client with `documentChanges` and that operation in
`resourceOperations`. A file is not deleted when it has unsaved changes or changed on disk since it was read.

| Kind | Offered on |
|---|---|
| `refactor.extract.function`, `.method` | a selection, widened to the statements it touches in the innermost block that holds it; `.method` inside a method |
| `refactor.extract.variable` | a selected expression |
| `refactor.extract.variableAll` | a selected expression that its function writes twice or more; one variable, declared before the first in the block that holds them all, stands for each. Refused when the expression calls or creates something, is written to, or may change between them, and when it may panic and would be evaluated where it was not |
| `refactor.extract.constant` | a literal; replaces every equal literal of the package |
| `refactor.extract.constantOne` | a literal that the package writes more than once; replaces that one only |
| `refactor.extract.toNewFile` | selected whole declarations, or the name of one (a group whose values depend on each other goes whole; on the name of a type it takes the methods, and the functions returning it, that its file declares, and nothing moves from another file). They move to a new file of the package named after the first, with the file's build constraint, name suffix and license header. Not offered when nothing would be left, for `init`, blank and `//go:embed` declarations, or in a file that imports `C`, has a `//go:linkname` or is an external test; not offered in a file the default build leaves out; refused when the move would change what initialization shows, and when a comment would be lost. Variables are initialized one at a time, the first in declaration order (files by name, test files last) whose dependencies are done, so a variable whose initializer does something (a receive, or a call as `safe_delete` judges it) may not change places with one that does something, reads a variable that is assigned or addressed, another package's variable or memory through a reference, or is used by code it can call without naming it. Every build configuration of the workspace is tried, with the test files when the file is one |
| `refactor.extract.interface` | the name of a struct type with methods; its exported methods, or all, in the same file |
| `refactor.inline.variable` | a local variable declared alone with its value and not assigned again |
| `refactor.inline.call` | the name in a call; that call only, a function's within its package |
| `refactor.inline.callAll` | the name of a function or method, in a call or its declaration; every call (a function's within its package), the declaration stays |
| `refactor.rewrite.eliminateDotImport` | a dot import; qualifies each use. Refused where the package name is taken or means something else at a use, and where a file of the folder, built or not, declares the package name or a name that would be qualified |
| `refactor.rewrite.safeDelete` | the name of a declared function, method, type, variable or constant that nothing uses; refused with the first use, assembly and an initializer that does something included. A file left with nothing in it is deleted, unless it is the last of a package that a blank import names |
| `refactor.rewrite.addContext` | the name of a function or method without a `context.Context` parameter; it and its callers get one; refused when assembly uses or implements one of them |
| `refactor.rewrite.removeParam`, `.moveParamLeft`, `.moveParamRight` | the name of a parameter |
| `refactor.rewrite.groupParams` | two or more selected parameters |

Two actions are told something first. They carry a command and are offered only to a client that declares
`workspace.applyEdit` and `experimental.interactiveResolve.inputTypes` with `string` and `enum`, gopls's extension. The
client sends the command to `command/resolve`, answers the `formFields` of the reply in `formAnswers` until the reply
has none, and then sends it to `workspace/executeCommand`, which ends in `workspace/applyEdit`. A field's `error` says why
the answer is refused. The command holds for the text its action was offered on only.

| Kind, command | Offered on | Asks for |
|---|---|---|
| `refactor.move.symbol`, `gorefactor.moveSymbol` | the name of a package-level declaration outside test files | a package of the module that can take it: not `main`, none that declares the name, that the move would close an import cycle with, or that needs a hidden `internal` package. A type takes its methods, and constructors that need it. Refused for a variable whose initializer does something or reads what may change (as `refactor.extract.toNewFile` judges both, another package's variable included), or whose absence changes the order of the other initializers in that sense (`move_symbol` moves it), for a declaration or method in a file with a build constraint, when it would delete the last file of a package that a blank import names, and whatever `move_symbol` refuses, and for a function or variable that assembly uses or implements |
| `refactor.rewrite.implementInterface`, `gorefactor.implementInterface` | the name of a type that is not an interface, pointer type or alias, outside test files | an interface of the workspace or of a package its module imports directly, or `error`, that the type lacks methods of and can be given them |

New names (`extracted`, `value`, `constant`, `params`) are ones the package does not use yet; rename them afterwards.
Generic functions are refused where the planners cannot write their type parameters. A refactoring that edits generated
files is warned about as a rename is.

Two limits: "Remove parameter" drops the argument of each call even where evaluating it could panic (`f(a[5])`). And an
extraction from a function whose caller recovers is not told apart: when the block panics without calling anything (a
write into a nil map) and a deferred function literal reads a variable that the block had assigned, the variable may
have its value from before the block.

### Generating code

Code actions that write code. Filling is offered where the types of the package show that something lacks. What they write is type-checked before it is offered to the editor, with the imports it
needs, except a test file that is new. A field, method or tag is checked with the packages that see the type, too.
Generating and extracting refuse, naming the file, to declare what a file that the build configuration leaves out declares.

| Kind | Offered on | Writes |
|---|---|---|
| `quickfix.stubMethods` | the error "does not implement ... (missing method ...)" | the missing methods after the type's, panicking, with the receiver name the type has. For `var _ I = (*T)(nil)` too, which is how to ask for an interface by name |
| `quickfix.declare` | an undefined name | a function or method where it is called, else a struct field or a variable, typed by what the code around asks. A variable that a loop adds to is declared before the loops |
| `quickfix` | a package name that is not imported | its import, when it is clear which package is meant |
| `refactor.rewrite.fillStruct` | a literal with fields left out | each missing field that the module's Go version has: the variable in scope of that name and type, else the zero value |
| `refactor.rewrite.fillSwitch` | a `switch` without a `default`, outside its cases | a case for each constant of the type, or each type of the workspace that implements the interface |
| `refactor.rewrite.addTags`, `.removeTags` | a struct's name (all fields) or selected fields | `json` tags in snake case; or no tags |
| `refactor.rewrite.invertIf` | an `if` with an `else` block, not `else if`, anywhere in its condition or blocks | the negated condition, with `==` and `!=` turned around, and with `<` and the other ordering operators turned around for integers and strings only, as NaN is unordered; `&&` and `||` by De Morgan, the order of evaluation kept. The blocks swap. Refused where a comment lies in the condition |
| `refactor.rewrite.splitLines` | the arguments of a call, the parameters or results of a function, or the elements of a literal, on one line with two or more | each one on a line of its own, with a trailing comma |
| `refactor.rewrite.joinLines` | the same lists, laid out over lines | all of them on one line. Refused where a comment lies in the list |
| `refactor.rewrite.changeQuote` | a string literal, not an import path | backquotes, or quotes for a raw one; a string that a raw literal cannot hold (a backquote, a carriage return, not UTF-8) or would show nothing of (control characters, a space of no width, a change of the writing direction) stays as it is |
| `source.addTest` | the name of a function that is not generic | a table test in the file's test file. A new test file needs a client that creates files, and has the build line of the function's file. A result that is a func is compared with nil |

The MCP tool `implement_interface` and the command `gorefactor.implementInterface` do what `quickfix.stubMethods`
does, for a named type and interface, generic ones and those outside the workspace included.

### Rename

`textDocument/rename` and `prepareRename` rename local names, package-level names, methods, fields of any struct
type, and packages at their package clause; it also moves packages and edits signatures, below. A rename covers every module of the workspace that uses the name, in one
answer: the modules of a `go.work`, opened or not, and those a `replace` directive joins. Other modules are left alone.
Edits are for the text of open documents, saved or not, and name their versions for a client that takes
`documentChanges`. The server writes no file, and answers `ContentModified` when anything changes while it plans.

- They are planned as the MCP rename tools plan them, on a second workspace that the first rename of the modules
  loads, which on this repository takes about 1 s and 800 MB of memory; later ones take under 1 s.
- Struct types that are identical are one type to Go: where values pass between two of them (assigned, passed,
  returned, converted, compared, or put in an interface and asserted back), the field is renamed in both. It is refused
  when one of them is outside the workspace.
- Refused: builtins, `init`, a command's `main`, what the standard library and dependencies declare, what a generated
  file declares, keywords and `_` as a new name, names that would be taken, shadowed or captured, unexporting a name
  another package uses, methods that an unnamed or outside interface may need, and methods of interfaces declared
  inside a function.
- Uses in generated files are renamed too. A `window/showMessage` warning then names those files, as the input of their
  generator needs the same change.
- A name is taken when the package or a file of it declares or imports it, a dot-importing package has it, or a type
  that has or embeds the renamed field or method has it too. `init` names no package-level declaration, and no package
  is renamed to `main`, `init` or a `_test` name. A method stays when a type from outside the workspace is used through
  an interface that would change with it.
- A rename that would leave a use as it is is refused: one in a test file that does not type-check, one a file with a
  syntax error may hold, or one in a file that no build includes, as a `//go:build ignore` program that imports the
  package. A local name is renamed in a test file that does not type-check. Nothing is renamed when a module that may use the
  name cannot be loaded.
- A function or variable that a `.s` or `.h` file of its folder, or one elsewhere by its import path, uses or implements
  keeps its name, as the program would no longer link. The refusal names the place.
- Renaming a package changes its package clauses and the qualified uses, but not the directory or the import paths.
  Comments are not changed, and renaming a receiver changes that method only.

#### Moving a package

A new name with a `/` on a package clause is a folder, from the module root (`internal/store`, or `store/` for one at the
root), and moves the package there: its files are renamed, and imports of it rewritten in every linked module. Test
files, files that no build includes and the other files of the folder move with it; folders below it that are packages
stay, as for `move_package`. The package is renamed only when its name was the folder's. The old folders are left empty.

It is refused when the folder is outside the module or in another one, has Go files or a file in the way, is inside the
package's own folder and exists, or is one `go` leaves out; to a folder named `main` or `init`; for the module root package; when an `internal`
folder would hide an import; for a client that cannot rename files; and where the move might not build or might strand
a file: cgo, C or assembly sources, a symlink, a `//go:linkname` or `go.mod` line naming the import path, a `//go:embed`
pattern that would match other files, a file of the folder with a syntax error or one with such an error that imports
the package, an import in a raw string, and a file that is not saved yet. Paths written in strings or comments, as in
`go:generate` directives and tests that read `../`, are not changed.

#### Editing a signature

On the `func` keyword of a declaration, `prepareRename` answers the signature, on one line, and the new name is the
signature wanted. Parameters are matched by name, and one kind of change is made at a time: one parameter added, one
removed, or all put in another order. Calls pass the zero value for an added one, a struct or array named as each calling file names it, with the import it lacks. It is planned as `change_signature`
plans it. Refused: a change of name, receiver, type parameters, results or the type of a parameter; a parameter that may
be renamed; unnamed parameters; a new name that a body already uses; a signature with comments, generic functions, `init`
and `main`; and whatever the planner refuses or leaves that does not type-check.

### go.mod and go.work

Open `go.mod` and `go.work` files get their errors, the formatting of the `go` command and, in a `go.mod`, hover and a
pkg.go.dev link on each requirement. The other features answer nothing for them.

- Errors are those of the syntax, replacements and `use` lines that name a folder without a `go.mod`, and what `go list`
  says of loading the module without the network: imports that no requirement provides, modules that are not
  downloaded, missing `go.sum` entries. They are worked out from the unsaved text, again after a change to the file, a
  save or a change on disk. Packages are loaded from the saved `go.mod`.
  A module with a vendor folder that `go build` takes is checked against it, and its hover has no `go mod why`.
- Hover gives the version, what `go mod why` says and the link; on a `use` line of a `go.work`, the module there. The
  link is to what replaces a requirement. `GOPRIVATE` modules get none.
- "Run go mod tidy" (kind `source.tidy`), and the quick fix "Add ... to go.mod" at the `go.mod` diagnostic or at the
  import in a Go file, use the network as `GOPROXY` and `GOPRIVATE` say, and only when picked. They run on copies of
  `go.mod` and `go.sum`, with the unsaved text of Go files, and ask the client to apply the changes, failing when it does not. They are offered to
  a client with `workspace.applyEdit`; one that cannot create files is refused when there is no `go.sum` yet. A module
  is tidied on its own, without its `go.work`.
- Nothing else done for these files reaches the network or writes a file: the `go` commands run with `GOPROXY=off`,
  `GONOPROXY=none`, and write to copies.

### Diagnostics

Open documents get compiler errors (errors), the findings of the `go vet` passes (warnings) and those of
gorefactor's analyzers (hints), pushed to a client that takes `publishDiagnostics`. Only other clients are offered
`textDocument/diagnostic`, as one that does both shows each twice. Unused imports and variables are tagged as
unnecessary, and `//nolint` is honoured.

A client that takes `publishDiagnostics` also gets the compile errors of the files that are not open, in every package
of the workspace's modules, test and generated files included, but not those of the module cache or the standard
library, under the default build configuration: once the modules
are loaded, and then for the changed packages and those that import them. They come without a version. A file that no
longer has errors, or is gone, gets an empty list, and closing a document leaves its compile errors and drops its other
findings. Vet and gorefactor findings are of open documents only.

A client that declares `publishDiagnostics.relatedInformation` gets the other places a diagnostic is about with it, such
as the other declaration of a redeclared name.

- They are worked out 200 ms after the last change: compile errors of the changed packages first, then of the open
  files of packages that import them, then the analyzers. A further change cuts this short.
- The files that are not open follow once there has been no change for 1 s, at once after loading.
- A package with syntax errors gets those only, and a package that imports it gets none, as the compiler checks
  neither.
- `unusedexport`, `unusedparam`, `singleimpliface` and `singleuserfunc` run when a file is saved, on what is on disk,
  and only if the whole module compiles. Their findings in a file go once its text differs, or when a save leaves the
  module not compiling.
- The passes that need facts about dependencies are left out, as in the `lint` tool: `inline`, `lostcancel`,
  `nilness`, `printf`, `unusedwrite` and `newexpr`, and `nolintlint` with them.
- A pull that a change overtakes is answered with `ServerCancelled`.

The `diagnostics` MCP tool lists the same for the workspace or one package, with compiler errors under every build
configuration and the findings under the default one.

## Linter

`gorefactor-lint ./...` runs the analyzers behind the `detect_*` tools with their default options, those listed
below, and the [bundled linters](#bundled-linters), outside the MCP server. `-nilnil` runs one of them, `-nilnil=false` all but that one, and `-fix` applies the
suggested fixes. The `lint` tool reports the same findings inside the server, with two exceptions. In packages that
`import "C"`, whose C declarations the server has no types for, only gorefactor's own analyzers, `wsl_v5` and the
bundled passes that run despite type errors report, and the tool lists the package as skipped. In cgo files themselves
`nilnil`, `nilreceiver` and those listed below report only in the server. And it leaves out the analyzers that need facts about
dependencies, whose code the server does not load: `inline`, `lostcancel`, `nilness`, `printf`, `unusedwrite`,
`newexpr`, `SA1019` and `nolintlint`. `cgocall` finds nothing there either. In the command, the other bundled passes say nothing
in cgo files, where `go vet` does.

`//nolint` or `//nolint:errorwrap,nilnil` keeps findings out, by the rules of golangci-lint: on the line of the finding,
or above a statement, declaration or package clause for everything in it. `//nolint:gorefactor` names all of
gorefactor's own analyzers, not the bundled linters. The MCP tools honour `//nolint` as well, the `fix_*` ones included.
Generated files are never reported on.

Gorefactor's own analyzers, but for the last four listed below, are a golangci-lint module plugin. `golangci-lint custom`
(v2.15.0, run with Go 1.27 or later) reads `.custom-gcl.yml` and builds `bin/custom-gcl`, which runs them once the
configuration enables them:

```yaml
version: "2"
linters:
  enable:
    - gorefactor
  settings:
    custom:
      gorefactor:
        type: module
```

These have no `detect_*` tool of their own:

| Analyzer | Reports | Fix |
|----------|---------|-----|
| `boolparam` | Exported functions with `bool` parameters | By hand: split the function or take an options struct |
| `ctxbackground` | `context.Background()` or `context.TODO()` in a function with a `context.Context` parameter | Use the parameter, or `context.WithoutCancel` of it where the code may run after a cancellation |
| `errmsgstyle` | Error strings that are capitalized, end with punctuation or start with "failed to" | Rewrite the string; "failed to" goes only if the message wraps its cause |
| `getterprefix` | Getters named `GetX` | The message holds the `rename_method` call |
| `paramcount` | Functions with more than 5 parameters; `-paramcount.max`, or `max_params` of `lint`, sets another limit | `change_signature group_params`, one function at a time |
| `receivername` | Receivers named differently than in the type's other methods | Rename to the most common name |
| `resultcount` | Functions with more than 3 results; `-resultcount.max`, or `max_results` of `lint`, sets another limit | By hand |
| `singleimpliface` | Interfaces declared in the package of their only implementation, test fakes counted | `move_symbol` if a single other package uses the interface, else by hand |
| `singleuserfunc` | Exported functions only one other package uses, unless their signature or body ties them to their package | `move_symbol` |
| `unusedexport` | Exported declarations the module does not use, or only in the tests of their package, interface methods nothing calls through the interface included; those in a Go file the module embeds count as used | `safe_delete` (with `propagate` for an interface method, also when only tests or unused code use it), or unexport by hand |
| `unusedparam` | Parameters no body reads, or every one of at least two calls passes the same constant for | `change_signature`, or rename to `_` where the signature has to stay |

A message names the MCP tool that fixes the finding, with its arguments, if there is one.

The last four judge by every package of the module under every build configuration; uses outside the module are not
seen. The `lint` tool asks the loaded workspace, `gorefactor-lint` loads the module once more for them. They are not in
the golangci-lint plugin, whose cache would not notice that an importing package changed.

A new linter is a package under `pkg/analyzers` that exports an `Analyzer`, plus its line in `pkg/analyzers/all`.

### Bundled linters

`gorefactor-lint` also runs:

- `govet`: the passes of `go vet`, and `inline`, `deepequalerrors`, `nilness`, `sortslice` and `unusedwrite`
- `modernize`: the suite of `golang.org/x/tools`
- `copyloopvar`, `durationcheck`, `errcheck`, `errorlint`, `ineffassign`, `intrange`, `makezero`, `mirror`,
  `predeclared`, `thelper`, `unconvert`, `unused`, `usetesting`, `wastedassign`
- `gocritic`: the checkers go-critic enables by default
- `misspell`: a short list of common typos, not a dictionary
- `staticcheck`: some of its checks, listed below
- `wsl_v5`, without its `decl` check
- `nolintlint`: `//nolint` comments that are malformed or suppress nothing. Names it does not know are left alone

`errorlint` has fixes for a comparison with a sentinel error, for a switch on an error variable whose cases are all
sentinels or `nil`, and for `v, ok := err.(T)` right before an `if` that alone reads `ok`. The rest it only reports:
`%w` in place of `%v` would make the inner error part of what callers can rely on.

The passes are listed in `pkg/analyzers/all/standard.go`, the other linters in `pkg/analyzers/all/linters.go`. There is
no `exptostd`: uses of `golang.org/x/exp` that the standard library covers are not reported.

A message ends in the names `//nolint` takes, as in `(govet printf)`: the first covers the whole group, the second one
pass. Flags take the pass, as in `-printf=false`. `nolintlint` needs the test files, so it skips packages that have some
under `-test=false`.

The `staticcheck` checks in `pkg/analyzers/staticcheck` are some of those of staticcheck, under its numbers:

- `SA`: not `SA4023`, `SA4031` and `SA5011`, which need data flow, `SA6000` to `SA6006`, which are about speed, `SA1015` and `SA3000`, which are about Go before 1.23 and 1.15, and not those that `govet` reports (`SA1014`, `SA1017`, `SA1028`, `SA2000`, `SA2002`, `SA4005`, `SA4018`, `SA4021`, `SA5009`, `SA5010`, `SA9006`) or `gocritic` does (`SA4000`, `SA4020`). Several of the others report less than staticcheck, as they follow no data flow.
- `S`: only `S1002`, `S1017`, `S1029`, `S1034`, `S1038`, `S1039` and `S1040`.
- `ST`: only `ST1005`, `ST1012` and `ST1019`.
- `QF`: only `QF1001` to `QF1004`, `QF1006`, `QF1008`, `QF1011` and `QF1012`.

`S1029` reports what `SA6003` would, `QF1011` what `ST1023` would and `SA1018` what `gocritic`'s `badCall` would on a
`Replace` of nothing. `//nolint` takes either name.

A `//nolint:staticcheck` where only a check that is not here would report counts as unused.

If `gorefactor-lint` prints `analysis skipped due to errors in package` for the standard library, the `go` command on
`PATH` is older than the one `go.mod` asks for. Put the newer one first on `PATH`, or use `go run`.

## Tools

### Workspace

| Tool | Description |
|------|-------------|
| `load_workspace` | Load a Go workspace for analysis and refactoring. The path must hold a `go.mod`; the error for one that does not names the modules near it |
| `workspace_status` | Show current workspace state |

### Refactoring

| Tool | Description |
|------|-------------|
| `implement_interface` | Declare the methods a type lacks to implement an interface (`io.Reader`, `shapes.Shape`, `Set[int]`), with bodies that panic |
| `move_symbol` | Move a function, type, constant, or variable between packages; refused when it would leave another build configuration broken, or make a package import an `internal` one it cannot see; so is a move of a function or variable that a .s or .h file of its folder, or one elsewhere by its import path, uses or implements, as the program would no longer link |
| `move_package` | Move an entire package to a new location. Non-Go files move with it (embed assets, `testdata`, scripts, with their file modes), and so does every file below it that no other package owns: a file stays behind when a directory between the package and the file directly holds `.go` files outside `testdata`, or a `go.mod`. A symlink or a `.git` directory among the carried files is refused, and so is a target file that already exists. Empty directories are not moved. Uses of the old package name are renamed; a file that cannot be renamed safely keeps the old name as an import alias and is listed in `skipped_sites`. Aliased and dot imports are only re-pathed. |
| `move_dir` | Move a directory of packages. Every other file under it moves too, hidden files included, with its file mode. A symlink, a `.git` directory outside `testdata`, a `go.mod` below the directory (outside `testdata`), or an existing target file is refused. Empty directories are not moved. Uses of the old package name are renamed; a file that cannot be renamed safely keeps the old name as an import alias and is listed in `skipped_sites`. Aliased and dot imports are only re-pathed. |
| `move_packages` | Move multiple packages at once, planned as one move: packages that import each other and files that import several of them see every new path and name. A mapping that shares a source or target with another is refused, and so is a target that already holds Go files. Non-Go files move with each package as for `move_package` (embed assets, `testdata`, scripts, with their file modes; files of a nested package or module stay). Uses of the old package name are renamed; a file that cannot be renamed safely keeps the old name as an import alias and is listed in `skipped_sites`. Aliased and dot imports are only re-pathed. |
| `rename_symbol` | Rename a symbol across the workspace; a method, dotted or bare, is renamed the way `rename_method` renames it. With `file` and `line` (and `column` when the line has two of the name) it renames a local variable, constant or type, a parameter, result, receiver, type parameter, label or import name, refusing a new name that would be shadowed or would capture another use. A function or variable that a .s or .h file of its folder, or one elsewhere by its import path, uses or implements, as the program would no longer link, is refused |
| `rename_method` | Rename a method on a type, refused when the method satisfies an interface declared outside the workspace (e.g. `fmt.Stringer`) or is a standard method (`String() string`, `MarshalJSON() ([]byte, error)` and the other signatures `go vet` checks), or would become one under the new name (`Name() string` renamed to `String`) |
| `rename_field` | Rename a struct field and update all references, including selector expressions, keyed composite literals, and promoted access through embedding. Where values pass between identical struct types, the field is renamed in all of them |
| `rename_package` | Rename a package. Uses of the old package name are renamed; a file that cannot be renamed safely keeps the old name as an import alias and is listed in `skipped_sites`. Aliased and dot imports are only re-pathed. |
| `extract_function` | Extract a code block into a new function; the block is whole statements on lines of their own, comments go along, and a variable that a closure or a kept address holds is passed by pointer (a function given `&x` is taken not to keep it) |
| `extract_method` | Extract a code block into a new method |
| `extract_interface` | Extract an interface from a struct's methods into `interfaces.go` of its package or of `target_package`; `package` picks the struct when several packages declare the name |
| `extract_variable` | Extract the first occurrence of an expression on the given lines into a variable declared just before its statement. Refused when evaluating it there could give something else (a loop condition, an `else if` or the right side of `&&` or `\|\|`, unless its operands never change; after a call in the same statement; part of a float constant), when it is written to or has its address taken, and when the result would not compile |
| `extract_constant` | Extract a literal into an untyped package-level constant and replace every equal literal in the files of the package that the default build configuration includes, test files too. The constant goes in the selected file when that is an unconstrained, non-test, non-generated file, else in the first such file. Literals match by kind and value as written (`0x10` matches `16`, `1` does not match `1.0`); import paths and struct tags are never touched, and occurrences where the name is shadowed or that sit in generated files are reported in `skipped_sites`. Refused when the name is predeclared, is declared or aliased as an import in any file of the package directory (whatever its build constraints), or is an import or dot-import name of a file of the default configuration |
| `inline_function` | Replace the calls of a function from its own package with its body. An expression is written in place, parenthesized and converted where needed, or as a call of a function literal when an argument would otherwise run twice, not at all or in another order. Statements get a block, with a variable for each argument that cannot be written where the body uses it. Refused when the body cannot act the same at a call: it returns early, defers or recovers, uses its variadic parameter, names something that means something else there, or has several statements where there is room for one expression. A call inside another call of the function is left, with a warning: run again. A local variable or import that only the calls used is removed, keeping a call that gave the variable its value; one that cannot be is listed in `skipped_sites` |
| `inline_method` | Replace the calls of a method in `target_file`, or without one in the whole workspace, with its body, under the same rules as `inline_function` |
| `inline_variable` | Replace the uses of a local variable with its value and remove the declaration; `line` picks one of several declarations of the name. The value is parenthesized, and converted when the variable has another type than the value alone. Refused when the result could differ: the variable is written again or has its address taken, a call or a new slice, map or pointer is used more than once, a call or a value that may change is used after the next statement or in another order, or constant arithmetic would become exact. Package-level variables and variables declared together (`a, b := f()`) are refused |
| `change_signature` | Change a function's parameter list and update all callers. `move_param` puts the parameters in another order, and the arguments of every call with them. `group_params` moves two or more parameters of one function into a new struct, and every call names each value in a keyed literal. `narrow_param` and `narrow_return` change one parameter or result from an interface to a concrete type that implements it and drop the type assertions that makes redundant; they refuse and list every site, in any package that can see the function, where it would not compile or a nil interface would become a nil pointer. Interfaces are found by go/types, so a same-named method with another signature is left alone. A standard method, one whose name and signature go vet's stdmethods checks (`MarshalJSON() ([]byte, error)`, `Format(fmt.State, rune)`, ...) or is `Error() string` or `String() string`, is refused by every subcommand, because the interface it satisfies relies on that signature; A method that satisfies an interface is refused unless `propagate` is set, which also changes the interface and its implementations; one that satisfies an interface outside the workspace (`io.Writer`) is always refused. When a body uses the removed parameter and every call passes the same constant, `remove_param` puts the constant in the body; it refuses when the calls differ. It also deletes each import that only the removed parameter's type or a dropped argument used, in every file it edits; dot and blank imports are never deleted. `add_return` and `remove_return` rewrite only the target (and, with `propagate`, its interface and implementations), found by object identity, and refuse and list every site they cannot rewrite: a call inside `return f()`, an argument or an expression, a func value, a `return g()` or bare return in the target, a dropped value that calls something, and, for `remove_return`, a removed variable that is read later. `remove_return` takes out any one result; of neighbouring results with the same type the last goes. A named result being removed must not be used in the body, except where the change deletes the use (its value in a return, the variable of a call that loses it) or where a `:=` among the body's own statements, before any other use, declares the name with the result's type (`x, err := h()`, `v, ok := m[k]`); a use inside a func literal and one that takes the address are refused, and so is a `:=` that is a call losing the result, any `:=` whose declared type differs from the result's (an untyped constant, a shift, `min` of typed values, a comma-ok on a named bool) or whose right side has an unknown type. A removed `error` is read-safe when it is bound by the call and never reassigned and every read is a nil check in an `if` condition (`err != nil`, `err == nil`, alone or in `||`/`&&`): those fold as if the error were nil, dropping the dead branch and keeping `else`/`== nil` branches and the init statement's call, and imports only the dead branch used are removed. A fold that would leave a label unused or the following code unreachable is refused. A variable declared inside a loop, switch or select body folds also when the same body assigns it again later; one from the loop header or outside the body does not. With `propagate`, `remove_return` also removes the result from a function that forwards the call whole (`return f()`), from the methods that must change with it and from the functions that forward those in turn; a removed error must be `nil` at every other return of them, and without `propagate` such a forward is refused. `remove_param` and `remove_return` also remove each local variable they leave unused (`x := load()` becomes `load()`, `x, err := f()` becomes `_, err := f()`). Every subcommand is type-checked before it is applied; new type errors refuse it (under `dry_run`: `success: false` with the errors as `blocking_issue`). Except for `narrow_param` and `narrow_return` the check covers only the packages the plan edits, and a check that cannot run is listed in `skipped_sites` |
| `add_context_parameter` | Add a `context.Context` parameter to a function and its callers; without `thread`, a method that satisfies an interface is refused unless `propagate` is set, and a standard method (`Error() string`, `MarshalJSON() ([]byte, error)`, ...) is refused in both modes; with `thread: true`, thread a real context transitively through every call chain in the workspace that reaches it instead; `stop_at` (thread mode only) lists functions where the climb stops. A function that a .s or .h file of its folder, or one elsewhere by its import path, uses or implements, as the program would no longer link, is refused, callers that would gain `ctx` included |
| `safe_delete` | Delete a symbol only if it has no references in any build configuration and, for a method, no interface its type is converted to needs it; `Type.Method` of a workspace interface deletes the method from the interface, and `propagate` deletes it with the methods that implement it (the same closure as `change_signature` with `propagate`); a call, or a type assertion or type switch case naming the interface (also `errors.As` and reflection through a pointer to it, and a generic function or type that asserts to the type argument, in a body, signature, field or embedded type), blocks, and code in any package that depends on the interface, tests included, that would stop type-checking is refused with the type errors (`force` lists them in `skipped_sites`, the first ten of each package and a count of the rest, and the confirmation dialog shows them; external tests are checked with the in-package test files of their package, `export_test.go` helpers included); a refusal names each reference as `file:line`; a name declared together with others that stay (`var a, b int`), and a constant whose removal would change the values of those after it, are refused, forced or not; a file left without declarations is deleted, unless it is the last of a package that a blank import names; a variable whose initializer may do something (a receive, or a call other than one that only makes a value: `errors.New`, `regexp.MustCompile`, `strings.NewReplacer`, `strings.Repeat`, `big.NewInt`, `time.Date`, `reflect.TypeFor`, `sync.OnceFunc`, `OnceValue` and `OnceValues`, `fmt.Errorf`, `Sprint` and `Sprintf` of constants, `template.New`, `Must`, and `Parse` on a template just made), and a declaration that an assembly or header file of the folder names (`·name`, `const_name`, `name__size`, `name_field`) or that one elsewhere names by its import path, are blocked like a reference; a struct field that is only set by key in composite literals goes together with those keys, unless a value makes a call or the struct is compared or may be read by reflection (a struct that reaches `any` only as a value held as `error` or `fmt.Stringer` is not, as fmt calls `Error` and `String`); any field delete is type-checked, so a positional literal or a struct conversion that would stop compiling refuses with the type errors (`force` lists them in `skipped_sites`). Uses through reflection on composite types, reflection on a value held as `error` or `fmt.Stringer` (`json.Marshal(err)`, `reflect.DeepEqual`), templates loaded from files, and generics outside the workspace that assert to their type argument are not seen. Otherwise asks the human user to confirm before deleting unless `force` or `dry_run` is set. `force` deletes the declaration and reports surviving call sites in `skipped_sites` rather than rewriting them |
| `batch_operations` | Run multiple refactoring operations atomically; each step is planned the way its standalone tool plans it |
| `run_go_fix` | Run go fix's modernizers in-process: every analyzer in `modernize.Suite` plus `inline`, or the subset named in `analyzers`. `appendclipped`, `bloop`, `fmtappendf` and `slicesdelete` are left out of the default set and run only when named. `inline` applies `//go:fix inline` directives on functions declared in the workspace, not ones from dependencies; `buildtag` and `hostport` are not covered. Each package is analyzed at the Go version of its own `go.mod`. Every fix is type-checked before it is applied; one whose result would not type-check is listed under `skipped` with the error and the others still go through. Generated files and fixes that overlap an earlier one are also listed under `skipped` (run again for the latter), and packages with type errors are not analyzed and are listed under `skipped_packages`. `dry_run` returns the diffs. Unexported functions with the directive that no longer have a caller are listed under `orphaned_helpers` after an apply. Fixes such as `errorsastype` write `if x, ok := ...; ok`, so run `fix_if_init_assignments` after this tool |

### Analysis

| Tool | Description |
|------|-------------|
| `diagnostics` | Compiler errors under every build configuration, and `go vet` and gorefactor findings, as [the language server shows them](#diagnostics), of the workspace or one `package` |
| `analyze_symbol` | Analyze a symbol's doc comment, usage, references, and dependencies |
| `find_implementations` | For an interface, the workspace types that implement it; for any other type, the interfaces it satisfies, from the workspace and from packages the workspace imports directly or whose interfaces its code mentions. Without `package` the type name must be declared in one package; an alias of that name counts only when no package declares it as a type. Matched by go/types, with `pointer_receiver` set when only `*T` satisfies the interface; `method` reports the matching methods instead. Runs under every build configuration |
| `call_hierarchy` | Who calls a function or method (`direction` `incoming`), or what it calls (`outgoing`), following the calls `depth` levels deep (default 1), under every build configuration. `symbol` is a name or `Type.Method`, interface methods included. Calls through interfaces are counted as in the language server: those through an interface declared outside the workspace, such as `io.Writer` or `error`, count only in the method's own package. Uses that are no calls are not listed, and a function listed before is marked `repeated`. A `symbol` that names several functions is refused with their places: narrow it with `package`, `Type.Method`, or `file` and `line` |
| `call_graph` | The `callers` or `callees` of a function, `depth` levels deep, with interface calls, function values, closures and callbacks resolved to the functions they may run. See [Semantic analysis](#semantic-analysis), as for the six below |
| `function_summary` | What a function does, its callees included: fields, globals, maps, slices, pointers and channels it reads and changes, where its results come from, what it lets escape, and what it hands to code with unknown effects |
| `value_flow` | Follow a parameter, result or field `forward` to where it goes, or `backward` to where it comes from, across functions and packages |
| `object_mutations` | The places that change objects of a struct type, or of one `field` of it |
| `field_usage` | The fields of a struct type that each function given one uses, its callees included |
| `shared_state` | Globals changed after initialization, objects a goroutine shares with the function that starts it, and objects held in several fields and changed through one |
| `call_structure` | Fan-out, reach and depth of each function, recursive groups, calls between packages, and packages that are called back by one they call |
| `package_outline` | List what each `.go` file of a package declares, with lines, fields and interface methods nested under their type. Test files and files that build constraints leave out are included, and files that do not type-check are listed as far as they parse |
| `search_symbols` | Find declarations in the workspace by the letters of their name, ranked as workspace symbols are in the language server; `Type.Name` for a field or method. At most 100 are returned, with `truncated` and `total` when there are more |
| `analyze_dependencies` | Analyze package dependency structure |
| `dependency_usage` | Count references to each go.mod module (with package and symbol breakdown, tests counted separately), to find dependencies with few call sites; `max_references` keeps the modules at or below N, and `0` lists unused direct requirements; `other_majors` / `multiple_majors` find modules used at several major versions. Merged across build configurations |
| `extraction_candidates` | List the declarations of one package as candidates to move out, each with the in-package declarations it drags along (`symbols` is the `move_symbol` argument; `tier` is how many), sorted lowest tier first, then largest; `max_dependencies` keeps tier at or below N, and `limit` is how many to return (default 50; `total_count` counts all). Also `used_by` and `needs_export` (unexported members staying code or tests reference). Each candidate lists `blockers`, the cheap-to-detect reasons `move_symbol` would refuse the set (test-file method, unexported field used by staying code and listed once, split interface, generated file, default-config-only code), and blocked candidates sort after unblocked ones of a tier. Tests add no dependencies; union over build configurations |
| `complexity` | Compute the cyclomatic and cognitive complexity of functions, closures included |
| `unused` | Find symbols that no build configuration uses; references from tests and from unused code do not count. Also finds methods of a named interface that no live code needs, judged by the calls, conversions, assertions and embeddings that need them, as `safe_delete` finds them: a value converted to, compared with or ranged into an interface that declares the method, or passed as a type argument whose constraint does, needs it; only tests or only unused code needing it is the cause then. A method counts as exported when its name is and its interface, or one embedding it, is exported or reachable from the type of an exported declaration. It stays when live code reaches it through a value that is not statically the interface (a struct embedding it passed to `any`), when the interface is asserted to, or when it is a marker with empty implementations; uses through reflection on composite types, templates loaded from files, and generics outside the workspace that assert to their type argument are not seen; `safe_delete` removes it, and `propagate` also the implementations nothing else uses |

### Code Quality Detection & Auto-Fix

| Tool | Description |
|------|-------------|
| `lint` | Run every analyzer with its default options, or the subset named in `analyzers`, and list the findings with a count per analyzer |
| `detect_if_init_assignments` | Find if/switch/type-switch init assignments (`:=` or `=`) that should be split into a separate assignment and check |
| `fix_if_init_assignments` | Split if/switch/type-switch init assignments into separate assignment and check statements |
| `detect_nil_receiver_checks` | Find methods that compare their own receiver to nil |
| `detect_nil_nil_returns` | Find `return nil, nil` (all-nil values with a nil error), except where every value is a slice |
| `detect_boolean_branching` | Find boolean parameters that control branching |
| `fix_boolean_branching` | Auto-fix boolean branching issues |
| `detect_deep_if_else_chains` | Find deeply nested if-else chains |
| `fix_deep_if_else_chains` | Flatten deep if-else chains into sequential guard clauses |
| `detect_switchable_if_chains` | Find if/else-if chains that map onto a tagged, tagless, or type switch |
| `fix_switchable_if_chains` | Convert those chains into switch statements; complements `fix_deep_if_else_chains` |
| `detect_early_returns` | Find conditionals that could be inverted into early-return guard clauses |
| `fix_early_returns` | Invert those conditionals so the happy path is no longer nested |
| `detect_redundant_negations` | Find negated boolean expressions that De Morgan's laws would simplify |
| `fix_redundant_negations` | Simplify those negations where doing so strictly reduces the `!` count |
| `detect_adjacent_string_literals` | Find string literals concatenated on one line (`"a"+"b"`, `x+"a"+"b"`) that one literal could spell; those split over several lines are left alone |
| `fix_adjacent_string_literals` | Join them into one literal of the same value |
| `detect_write_only_locals` | Find local variables that are only written (assigned, incremented, appended to when no other slice shares the array, a map nothing else holds, struct fields) and never read, with whether `fix_write_only_locals` deletes each (`fixable`, with the `reason` when not): a write that calls, receives, or can panic (index, dereference, division, shift, type assertion, interface comparison, slice-to-array conversion, a `make` of a size that may panic), or sits in an init or post statement or under a label, is kept |
| `fix_write_only_locals` | Delete those variables with their declarations and writes, and the variables only those writes read. A variable among several on the left of an assignment becomes `_`; an `if` left empty goes when its condition has no effects; unused imports go. A variable whose removal would leave another unused (a range variable) stays and is listed under `skipped`. Each fix is type-checked first; one that does not type-check is refused and listed under `skipped` with the error |
| `detect_improper_error_wrapping` | Find improperly wrapped errors |
| `fix_error_wrapping` | Auto-fix error wrapping. `exclude_functions` and `exclude_sites` (`file:line`) leave functions and single lines alone |
| `detect_missing_context_params` | Find functions that should accept `context.Context` |
| `detect_environment_booleans` | Find environment variable boolean patterns |
| `detect_variadics` | Find variadic functions, methods and interface methods, counting how many calls pass zero, one or many variadic arguments or spread a slice, across all build configurations; a variadic with `zero_args == call_sites` can be removed with `change_signature remove_param` |
| `detect_unused_params` | Find parameters no body reads, across all build configurations, with the call-site count and whether `change_signature remove_param` accepts removing each (`fixable`, with the `reason` when not, and `propagate` when it needs `propagate`, also for a function whose call another function returns whole); exported functions may still be called from outside the workspace |
| `detect_always_nil_errors` | Find functions whose last `error` result is nil on every return, across all build configurations, with the call-site count and whether `change_signature remove_return` accepts removing the result, planned under every build configuration (`fixable`, with the `reason` when not, and `propagate` when it needs `propagate`); exported functions may still be called from outside the workspace |

### Import Management

| Tool | Description |
|------|-------------|
| `clean_aliases` | Remove unnecessary import aliases |
| `standardize_imports` | Rewrite imports to use the alias each rule requires for a matching import path pattern |

### Package Organization

| Tool | Description |
|------|-------------|
| `create_facade` | Create a facade package that re-exports symbols |
| `generate_facades` | Generate facades for a set of packages |
| `update_facades` | Update existing facades after changes |
| `move_by_dependencies` | Move symbols shared by several packages to a common package; a move that would break a build configuration is skipped and reported |
| `organize_by_layers` | Organize packages into architectural layers |
| `detect_cycles` | Report import cycles, including those through in-package test files |

### Mutation testing

| Tool | Description |
|------|-------------|
| `mutation_run` | Change the code in scope in small ways and check that a test fails for each change. Takes a `package` (`./...` for all), `file`, `function` or `changed_since` (a git revision). Returns a score per package and a job ID; a long job goes on in the background, and `job` waits for it |
| `mutation_report` | List mutants of a job by status (`survived` by default) with file, line, original and mutated code and the tests that reach them, one at a time unless `limit` says otherwise |
| `mutation_ignore` | Mark a mutant that behaves like the original code, with a reason. Saved in `.gorefactor/mutation-ignore.json`, which belongs in version control |

The score is the share of mutants that made a test fail or run on (`killed`, `timeout`) among those and the ones that were `survived`, `undecided` or `uncovered`. `undecided` means that the slowest tests that reach the mutant were left out and the others passed: run it again with a higher `test_seconds`, best on one function. The operators flip comparisons, swap `&&` and `||`, negate conditions, swap `+` and `-`, drop error checks, return zero values and delete statements. Generated files are left out.

All mutants of a run are built into the test binaries at once and switched on one at a time, through `go test -overlay`, so source files stay as they are. The tests themselves run in their real folders with the permissions of the server, and on code that is wrong on purpose: **do not run this on code that deletes files or talks to real services.** A package's own tests come first, and what they miss is tried with the tests of packages that import it, unless `own_tests_only` is set. Mutants share processes; `isolate` gives each its own, for tests that depend on global state, and `parallel: 1` keeps tests that share files or ports apart. Only `TestXxx` functions count. Those that fail without any mutant are listed in `unusable_tests`, which includes tests that rely on `t.Name()`, as they run as subtests.

A mutant marked `leaves_unused` only differs from code that compiles by a variable or import that is no longer used, so making the edit by hand takes removing that too.

## Semantic analysis

`call_graph`, `function_summary`, `value_flow`, `object_mutations`, `field_usage`, `shared_state` and `call_structure` answer from the [SSA form](https://pkg.go.dev/golang.org/x/tools/go/ssa) of the workspace. They return facts with the places that show them, and no judgement of the code. The Go package behind them is `pkg/semantics`.

**Certainty.** A `proven` fact holds whenever the code at its position runs. A `potential` one is one of several possibilities: a callee among several, a value merged from two branches or with a constant, an element of a container, something only some instances of a generic function do. Neither says that the code does run.

**Names.** Functions have ids such as `example.com/m/billing.Invoice.Charge`, with `$1` for the first closure in one. Every tool that takes a `symbol` accepts an id. Objects are named by where a function gets them: `receiver.db`, `parameter[0].Items[*].Price`, `captured total`, a global variable, or the place that allocates them. `[*]` stands for any element, `[key]` for any key of a map, and a trailing `...` for any fields that follow.

```
billing.Charge
  read   parameter[0].Total
  write  parameter[0].Status
  write  parameter[0].Account.Balance   via billing.Account.Debit
```

**What is followed.** Calls are resolved exactly when static, by the flow of values for function values and interface calls, and by the implementations in the workspace when no value is seen to flow. Effects are propagated through calls, recursive ones included, so asking for a summary does not walk the call chain again. Values are followed through local variables, parameters, results, fields, pointers, interface conversions, phis and closures. Instances of a generic function are analysed separately and reported as one.

**Build configurations.** A query is answered under one configuration: `build_config`, or the first one that declares what is asked about. Test files are left out unless `include_tests` is set.

**Performance.** The SSA form is built on the first query and kept until a source file changes; summaries are computed for the functions a query reaches, and kept too. On this repository (180,000 lines, 7,000 functions) building takes 0.6 s, resolving all calls 0.3 s, and most queries less than a second after that. The summaries of the whole workspace take about 17 s, and with them the analysis holds some 400 MB. Functions that all call each other, as in a decoder, cost more than others of their size. What is kept for a build configuration other than the first is dropped after each query. A cancelled query stops, and keeps the summaries it has computed. `go test ./pkg/semantics -run - -bench .` measures all three.

**Limitations.**

- Code outside the workspace is not analysed: calls into it have unknown effects, and callbacks it is handed as interface values are not known to be called. Function values it is handed count as called from there.
- Packages that do not type-check, or that use cgo types, are listed in `unanalyzed_packages`.
- Parameters, global variables, results of unknown code, and different fields of one of them are taken not to point to the same object.
- The order of statements counts only for telling whether a stored value is the one read. A write that is always overwritten still counts.
- The elements of a container are not told apart. Recursive data is followed for one round, then summarised with `...`.
- Reflection, `unsafe` and assembly are not followed.
- Sizes are bounded: values with more than 24 origins, objects with more than 100 stores, functions with more than 300 effects and calls with more than 16 possible callees are taken together or counted as unknown. A summary that lost stores to a bound is marked `incomplete`.
- `unknown` in a summary names every such call of the function itself, but of those further down only one for each object handed over.
- `shared_state` does not know about locks. Goroutines are those started by a `go` statement, `sync.WaitGroup.Go`, `errgroup.Group.Go` and `time.AfterFunc`. One started by a callee that waits for a group or receives from a channel is taken to have ended when the callee returns.

## Build configurations

Files are selected with the Go toolchain's own rules: `//go:build` and `// +build` lines, `_GOOS` and `_GOARCH` file name suffixes, and cgo. A single configuration never contains every file of a repository, so GoRefactor computes a covering set of build configurations when the workspace loads: the host's default configuration plus the fewest additional combinations of tags, GOOS and GOARCH such that every file is included in at least one. The set is derived from the files themselves; there is nothing to configure. Files with `import "C"` are type-checked, and `C.*` expressions are never edited.

`load_workspace` and `workspace_status` report the set as `build_configs` (name, GOOS, GOARCH, cgo, tags and the number of files only that configuration adds) and list `uncovered_files`: files no configuration can include, such as `//go:build ignore`, an unsatisfiable constraint, or a file that does not parse.

These tools plan under every configuration and merge the results: `rename_symbol`, `rename_method`, `rename_field`, `change_signature`, `add_context_parameter`, `inline_function`, `inline_method`, `safe_delete`, `unused`, `detect_variadics`, `detect_unused_params`, `detect_always_nil_errors`, `find_implementations` and `call_hierarchy`. Declarations of the same package, receiver and name in differently constrained files are changed together, identical edits are applied once, and conflicting edits abort the operation naming both configurations. `safe_delete` is blocked by a reference in any configuration, and `unused` reports a symbol only when no configuration uses it, where references from `_test.go` files and from unused code do not count. `move_symbol` is planned in the default configuration and refused when another configuration references or declares the symbol.

`rename_package`, `move_package`, `move_dir` and `move_packages` do not plan per configuration: they rewrite every `.go` file in the tree regardless of build constraints, so there is nothing to merge. A package is addressed by an absolute directory, a path relative to the workspace root, an import path, or a path suffix that matches exactly one directory.

`batch_operations` plans each step as the standalone tool would: `rename_symbol`, `rename_method` and `rename_field` steps under every configuration, `move_symbol` steps as described above, and `rename_package` and `move_package` steps under every configuration. Every step is planned against the unmodified workspace, and two steps whose edits overlap fail the batch. `safe_delete` steps (`symbol`, `source_file`, optional `line` and `propagate`) are planned together under every configuration: uses inside code the batch deletes do not block, any other use refuses the batch, and there is no force. `move_by_dependencies` picks its candidates in the default configuration and plans each like `move_symbol`; every candidate that passes is then moved in one combined plan, whatever its source package. A candidate whose move is refused, or that uses a symbol moved in the same call from another package, stays where it is and is listed in `skipped_sites`.

`dependency_usage` merges references across configurations, counting a file several configurations check once. `detect_cycles` and `analyze_dependencies` read the imports of every configuration. Cycles are found under each configuration separately, since a linux-only edge and a windows-only edge never close one; `cycles` and `test_cycles` (and `dependency_graph.ImportCycles` and `TestImportCycles`) are lists of `{packages, configs}`: one entry per group of mutually importing packages (a test cycle: per package), with the path found in the first configuration where the group is cyclic, so a package in the group may not appear in it; `configs` names every configuration where the group is cyclic and is omitted when that is all of them. Both return `build_configs` when there is more than one. In `analyze_dependencies`, `PackageImports`, `PackageDeps`, `package_coupling` and `backwards_dependencies` are the union over the configurations and symbol counts count each declaration once; `suggested_moves` is computed in the default configuration only, like the candidates of `move_by_dependencies`.

`analyze_symbol` looks the symbol up in every configuration and counts its references in all of them, each position once. File, line and column are those of the default configuration if it declares the symbol, otherwise of the first configuration that does; `declarations` lists every declaration with the configurations that declare it, when there is more than one. It returns `build_configs` when there is more than one configuration, and `uncovered_files` for files beside the symbol or its references that no configuration type-checks.

`find_implementations` looks the type up in every configuration and reports each implementation once; an entry found by only some configurations lists them in `configs`. It returns `build_configs` when there is more than one configuration, and `uncovered_files` for files in the directories involved that no configuration type-checks.

`generate_facades` and `update_facades` read every `.go` file of the source packages whatever its build constraints. Symbols from unconstrained files are re-exported from `facade.go`; symbols from a constrained file go into a separate `facade_*.go` that is built exactly when the declaring file is: the same `//go:build` line (ANDed with `cgo` when the source imports `C`) and the same GOOS/GOARCH file name suffix, so the facade compiles under every configuration the source does. A symbol declared in several constrained files is re-exported in each matching facade file, and each file imports only the packages it uses. Both tools regenerate the whole set of `facade*.go` files marked as generated by gorefactor: changed files are replaced, files no longer needed are deleted, and a hand-written file is never touched (a hand-written file standing where a facade file belongs is an error). Generic functions and types are left out. Files no configuration includes (such as `//go:build ignore`) and files of another package are ignored, and `facade.go` is always written when the source has an unconstrained file, so the facade builds under every configuration. `create_facade` does not take constraints into account.

The per-file tools (the `detect_*` and `fix_*` analyzers other than `detect_variadics`, `detect_unused_params`, `detect_always_nil_errors`, `complexity`, `extract_*`, `inline_variable`, the import tools, `create_facade` and `organize_by_layers`) only see files the default configuration includes.

Plan results from the tools that plan under every configuration carry:

- `build_configs`: the configurations the plan was computed under, when there is more than one. An abort message names the configuration it came from.
- `uncovered_files`: files in the reached packages, and test files in the packages that import them that name a changed exported symbol, that no configuration could type-check, with the configurations that include them and the reason. The plan holds no edits for them. A file that mentions a changed symbol also appears in `skipped_sites` and must be updated by hand.
- `type_errors`: reached packages that have type errors in non-test files, per configuration. Uses inside the erroring code may be missing from the plan.

Each `unused` item has a `reason` (`No references found`, `Only referenced in declarations`, `Receiver type is unused`, `Only referenced from tests`, `Only referenced from unused code`); `safe_to_delete` is true only for an unexported symbol with no references outside its own declaration. When `referenced_from` is present, those tests or unused callers must go first and `safe_delete` refuses while they exist. Exported symbols are never marked safe, because use outside the workspace is not visible. `unused` returns `build_configs` when there is more than one, and `possibly_used` for symbols that a file no configuration type-checks, or an unresolved name in a file with a type error, may use. A constant of a defined type is listed there too when live code may give that type an equal value at run time: a non-constant conversion (`Color(s)`), or a pointer holding the type passed as an empty interface, as to `json.Unmarshal(b, &cfg)`; `possible_use` is that site. `safe_delete` refuses such a constant unless forced.

Test files are excluded from type-checking one file at a time, and only those that themselves have type errors. A reached package is refused when dropping its erroring test files does not leave the remaining ones error-free, because then the files that use the changed symbols cannot be identified.

A cross-configuration operation on a repository with about 600 packages and five configurations takes about 10 seconds and peaks around 6 GB of memory; single-configuration workspaces are unaffected.

## Safety

GoRefactor validates all transformations before applying them:

- Compilation validation
- Import cycle detection
- Visibility rule enforcement
- Name conflict detection
- Reference tracking across the workspace

A file watcher keeps the workspace state current as files change on disk.

A plan is written all or nothing. Every file's new content is computed before anything is written, and if a file then fails to write or delete, the files already written are restored and directories created for new files are removed. A moved file that is not Go keeps its bytes and its file mode, including when it is restored.

A file with CRLF line ends keeps them when a tool writes it.

GoRefactor does not edit a file that carries the Go generated-code header (`// Code generated ... DO NOT EDIT.` before the package clause), except that `rename_symbol`, `rename_method`, `rename_field` and `rename_package` rename the uses of a hand-written declaration there, and list those files in `generated_files`; what a generated file declares they refuse to rename. Another operation whose plan edits one is refused before anything is written, the allow-breaking setting cannot override it, and `dry_run` returns `success: false` with a `blocking_issue` naming the files, diffs still shown. Change the generator's input and regenerate. `move_package`, `move_dir`, `move_packages` and `rename_package` still relocate generated files and rewrite their package clause and import paths, keeping the header. `touch` and `run_go_fix` skip generated files and report them as `skipped` with a reason. The analyzers report nothing in generated files, so the `fix_*` tools work on the rest and list those files in `generated_files`, and `lint` counts them in `generated_files_skipped`.

`fix_early_returns` covers three shapes that `fix_deep_if_else_chains` does not, since that one only fires when an `else` is present and nesting already exceeds a depth threshold. `guard_clause` is `if cond { body }` as the last statement of a function, rewritten to `if !cond { return }` followed by the body. `loop_continue` is the same shape as the last statement of a `for` or `range` body, rewritten with `continue`. `else_after_return` is `if cond { …; return } else { body }`, rewritten by dropping the `else` and dedenting its body. A single call rewrites control flow across every matching function in the workspace at once, so preview it with `dry_run` before applying.

Its restraint is deliberate and worth understanding, because it explains most findings reported as `fixable: false`. It never invents return values: a guard needs a terminating statement, and rather than synthesizing `return nil, 0, ""` from the result types — which would turn an `error` result into a silent nil-error success path — it refuses. In practice this costs nothing, since Go already requires a function with results to end in a terminating statement, so a trailing bare `if` only ever occurs in a result-less function. It also refuses any rewrite where dedenting a block would redeclare a name that already exists in the scope the block lands in (including parameters and named results, which share the function body's scope), since `x := 1` twice in one scope does not compile. Conditionals carrying an init statement (`if v, err := f(); err != nil`) are skipped entirely: those names are scoped to the if statement, and hoisting the body out would move references out of the scope that declares them. `else if` ladders are left alone — only a plain `else` block is collapsed. Nested matches never both fire; the outermost wins, because two overlapping rewrites of the same region cannot be applied together. One incidental effect: any file the tool touches also gets its imports regrouped and gofmt'd, which is the serializer's standard behaviour for every mutating tool, not something specific to this one.

`fix_deep_if_else_chains` works on a whole chain — `if C0 {B0} else if C1 {B1} … else {F}` — and rewrites each link with one of two moves. When a branch already hands control away, the `else` after it is redundant, so it emits `if Ci {Bi}` and carries on at the same level; nothing is negated, and the author's condition polarity survives. At the *last* link, when the final `else` hands control away, it inverts instead: `if !Ci {F}` followed by the body dedented, which is the move that actually removes a level of nesting. Inversion is confined to the last link because inverting an earlier one would pull the remaining `else if` links inside the new guard, nesting rather than flattening; and between the two moves it inverts only when that pays, meaning when the body cannot be elided or when the `else` is strictly the shorter branch, so the short branch is the one that ends up in the guard. "Hands control away" is Go's own definition of a terminating statement, so a branch ending in an if-else whose arms all return counts, as does one ending in `for {}` or an exhaustive `switch`.

What it will not do is hoist an `if init; cond` header. Those declarations are scoped to the whole if statement, so inverting the condition would strand them — and hoisting them safely, including downgrading a colliding `:=` to `=`, is exactly what `fix_if_init_assignments` already does. A link declaring variables in its header therefore keeps them: it can still be elided, but never inverted, so one level of nesting survives. **Run `fix_if_init_assignments` first when a chain declares variables in its `if` headers**, and the same chain flattens the rest of the way. The tool tells you when this applies rather than leaving you to guess: a finding can come back `fixable: true` *and* carry a reason, which means it was flattened as far as it safely could be and names the tool that gets you further. It also declines a chain containing a multi-line raw string literal, since flattening shifts indentation between nesting levels and inside a back-quoted literal that whitespace is part of the value, not layout.

`fix_redundant_negations` is a cleanup pass, not a standalone rewrite. `fix_early_returns` and `fix_deep_if_else_chains` both negate conditions through the shared `srctext.PushNeg`, which already distributes De Morgan on the spot rather than emitting a blunt `!(...)` wrapper, so most of their output needs no cleanup at all. What `PushNeg` cannot see through is an operand it has to treat as opaque — a call, say — where it puts a single `!` in front and leaves whatever is inside alone; a `!!` buried in a call argument is the residue that survives. `fix_redundant_negations` is what clears that up afterwards, pushing the `!` inward with De Morgan's laws — `!(!a && !b)` becomes `a || b`, `!!x` becomes `x`, `!(a == b)` becomes `a != b` — but only where a rewrite strictly reduces the number of `!` operators in the expression. `!(a && b)` is deliberately left alone, because its De Morgan dual `!a || !b` has *more* negations (one becomes two), not fewer; there's no taste call involved, just an operator count that either drops or doesn't. That rule also bounds repetition: every fix lowers the file's total negation count, so running the tool repeatedly converges rather than oscillating. The intended workflow is to run it after `fix_early_returns` or `fix_deep_if_else_chains` to collapse whatever negation those fixers could not push inward themselves.

`rename_field` has a couple of limitations worth knowing about. If the field being renamed has no struct tag, its `encoding/json` (and yaml/db) key is derived from the field name, so the rename silently changes the wire format; a field with an explicit tag like `json:"name"` is unaffected, since existing struct tags are never rewritten. Reflection-based and string-literal field access, such as `reflect`'s `FieldByName("Name")`, can't be detected by static analysis and won't be updated. Renaming an embedded field is also not supported, since that's really a type rename — use `rename_symbol` on the embedded type instead. In a workspace with a production import cycle the importing package has no type information about the cycle, so `rename_field` refuses when a file with a type error has an unresolved identifier named like the field.

`add_context_parameter`'s `thread: true` mode threads a real `context.Context` transitively through every call chain that reaches the function, and it makes a few judgment calls worth understanding before trusting the diff. A call inside a closure — `go func(){...}()`, a `defer`, a callback — is treated as a threading root: it gets `context.TODO()` and the enclosing function is not climbed, *unless* the closure itself captures a ctx already in scope, in which case that capture is used instead. This is deliberate, and it's the most likely reason to see an unexplained `context.TODO()` in the diff. When a goroutine does capture an in-scope ctx, threading it through is usually the right call, but it can also be a real bug: a request-scoped context handed to a goroutine that outlives the request is a cancellation hazard, so review every goroutine the diff touches, not just whether it compiles. Interface handling has two separate blind spots. First, an implementation of a workspace-declared interface that lives outside the loaded workspace (another module, an untouched sibling repo) is invisible to the traversal, which only ever scans workspace packages — rewriting the interface will silently break that implementation. Second, detection of interfaces declared *outside* the workspace, which is what triggers an abort, is best-effort: it catches interfaces reachable from direct imports and from types that already appear in the workspace's own type information (which is how `http.Handler`, `io.Writer`, `sort.Interface`, and `fmt.Stringer` get caught), but it misses two kinds of satisfaction: that visible only through `any`/reflection for an interface outside the standard-method list (a library-defined interface looked up by method name, for instance), and that of interfaces from imports that are only transitive and never named in a workspace signature. The standard-method list covers the methods `go vet` checks plus the encoding methods `json`, `xml`, `gob` and `encoding` look up through reflection (`MarshalText`, `MarshalBinary` and their `Unmarshal`/`Append` forms), so changing one of those signatures is refused by name and signature instead of breaking the implementation unseen. A package with type errors in non-test files keeps whatever partial type information was recovered and is listed in `type_errors`; threading through it can misclassify a caller as having no context in scope, so make sure the workspace builds first. `t.Context()` is emitted unconditionally at test roots and test helpers and requires Go 1.24+; a module still on an older `go` directive won't compile until it's bumped. `t.Context()` is cancelled before `t.Cleanup` functions run, so a testing-parameter helper called directly from a `Cleanup` closure is climbed like an ordinary function and the closure passes `context.TODO()`; a helper reached only transitively from a `Cleanup` closure still passes `t.Context()`, so review such call sites. `stop_at` lists functions where the climb stops: `Name` for a package-level function, `Type.Method` for a method or interface method, or `path/file.go:Type.Method` / `path/file.go:Name` to disambiguate. An unknown or ambiguous entry is an error, and the ambiguous error lists the file-qualified candidates. A stop keeps its signature; calls inside it pass a ctx already in scope, else `context.TODO()`, and its interface and other implementers are untouched. Each stop that took effect is listed in `skipped_sites` with a reason starting `stop_at:`; that is where a hand-written `...WithContext` variant goes, and it is not a build break. Naming the seed as a stop is an error, as is a stop that another function's interface expansion reaches (stop every implementer that reaches the seed, or none); a stop the climb never reaches is ignored silently. When the climb would have to edit a generated file, a declaration there gaining ctx or a call site there needing the argument, it refuses with no changes, naming the generated files and the hand-written functions to pass as `stop_at` in `path/file.go:Type.Method` form. For a hand-written `NativeBridgeWrapper.MapSearch` satisfying a generated `NativeBridge` interface, pass `stop_at: ["NativeBridgeWrapper.MapSearch"]` and hand-write `MapSearchWithContext`. If the threaded function is itself declared in or called from generated code, no stop helps and the message says to change the generator.

A `context.TODO()` left at a root is a marker, not a fix: `main` almost certainly wants `context.Background()` plus signal handling, and the tool won't write that for you. Adding a context parameter to an exported function is also a breaking API change for anything outside the workspace calling it. And as with every operation here, reflection is invisible to it, and so are generators and their templates (generated files in the workspace are seen and protected, as described under Safety); files excluded by build constraints are covered by the build configurations described above, except those listed in `uncovered_files`.

Threading aborts outright — making no changes at all and returning an error — in two cases: when a function it would thread through is a method satisfying an interface declared outside the workspace, since adding ctx would silently stop it satisfying that interface; and when the function is ever used as a value rather than called (`var h = Seed`, `Seed` passed as a callback or taken as a method value). Both are refusals by design: the tool would rather stop than hand back a half-threaded workspace that doesn't compile.

## Development

```bash
make test           # Run all tests
make test-coverage  # Run tests with coverage report
make lint           # Run gorefactor-lint on this repo, without the analyzers in LINT_BACKLOG
make fmt            # Format code
make dev            # Format, build, and test
```

## License

MIT License - see LICENSE file for details
