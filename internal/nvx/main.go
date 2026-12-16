package nvx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var yesFlag = false
var quietFlag = false
var verboseFlag = false
var agentModeFlag = false

// exposePortsFlag holds --expose values, which add to whatever
// isolation.network.expose_ports already lists rather than replacing it.
//
// A package-level variable, like quietFlag above, rather than a sixth value out
// of parseStartupFlags: that already returns five booleans and every caller
// spells out the ones it does not want.
var exposePortsFlag []string

// connectPortsFlag holds --connect values: host services the sandbox may reach.
var connectPortsFlag []string

func init() {
	// Started as npm.exe (a Windows shim is nvx hard-linked under the wrapped
	// command's name), this process is `nvx shim npm ...`. Rewritten before the
	// flag parser looks, so that npm's own arguments stay npm's: a --no-sandbox
	// typed after `npm` must reach npm, not switch off the sandbox.
	if self, err := os.Executable(); err == nil {
		os.Args = shimInvocationArgs(self, os.Args)
	}
	var yes, noSandbox, strict, standard bool
	os.Args, yes, noSandbox, strict, standard = parseStartupFlags(os.Args)
	yesFlag = yes
	noSandboxFlag = noSandbox
	// If both are passed, fail toward more containment, not less.
	strictFlag = strict
	standardFlag = standard && !strict
	applyEnvironmentFlags()
}

// applyEnvironmentFlags turns on the flags nvx also reads from the environment.
func applyEnvironmentFlags() {
	if os.Getenv("NVX_QUIET") == "1" || strings.EqualFold(os.Getenv("NVX_QUIET"), "true") {
		quietFlag = true
	}
	if os.Getenv("NVX_VERBOSE") == "1" || strings.EqualFold(os.Getenv("NVX_VERBOSE"), "true") {
		verboseFlag = true
	}
	if agentModeEnvSet() {
		agentModeFlag = true
		// quietFlag gates success and info lines only. Warnings, errors and
		// refusals still print, so this hides progress chatter and not security
		// output. It does not set yesFlag. Agent mode refuses whatever would ask,
		// where it used to approve every check. See autoApprovalSource.
		quietFlag = true
	}
}

// addExposePortFlag records one --expose value. A bad one is refused loudly
// rather than ignored: the developer asked for a port to be reachable, and
// silently not publishing it leaves them debugging a server that looks fine.
func addExposePortFlag(v string) {
	if _, err := parseExposeSpec(v); err != nil {
		LogError("--expose: %v.", err)
		LogInfo("Use --expose <port-inside-the-sandbox> or --expose <inside>:<host>, e.g. --expose 5173:8080.")
		os.Exit(1)
	}
	exposePortsFlag = append(exposePortsFlag, v)
}

// addConnectPortFlag records one --connect value.
func addConnectPortFlag(v string) {
	if _, err := parseConnectSpec(v); err != nil {
		LogError("--connect: %v.", err)
		LogInfo("Use --connect <port-on-your-machine> or --connect <host>:<in-sandbox>, e.g. --connect 9222:19222.")
		os.Exit(1)
	}
	connectPortsFlag = append(connectPortsFlag, v)
}

func parseStartupFlags(args []string) ([]string, bool, bool, bool, bool) {
	if len(args) <= 1 {
		return args, false, false, false, false
	}
	filtered := []string{args[0]}
	yes := false
	noSandbox := false
	strict := false
	standard := false
	i := 1
	for ; i < len(args); i++ {
		switch args[i] {
		case "-y", "--yes":
			yes = true
		case "-q", "--quiet":
			quietFlag = true
		case "--verbose":
			verboseFlag = true
		case "--agent-mode":
			// Refuse whatever would ask, and say less. It does not set -y. See
			// autoApprovalSource.
			agentModeFlag = true
			quietFlag = true
		case "--no-sandbox":
			noSandbox = true
		case "--strict":
			strict = true
		case "--standard":
			standard = true
		default:
			// --expose=<port>, and --expose <port>. Both spellings, because the
			// other valued flag nvx accepts (--filesystem-provider=) uses the
			// first and every developer's muscle memory from docker -p uses the
			// second.
			if v, ok := strings.CutPrefix(args[i], "--expose="); ok {
				addExposePortFlag(v)
				continue
			}
			if args[i] == "--expose" && i+1 < len(args) {
				addExposePortFlag(args[i+1])
				i++
				continue
			}
			if v, ok := strings.CutPrefix(args[i], "--connect="); ok {
				addConnectPortFlag(v)
				continue
			}
			if args[i] == "--connect" && i+1 < len(args) {
				addConnectPortFlag(args[i+1])
				i++
				continue
			}
			filtered = append(filtered, args[i:]...)
			return filtered, yes, noSandbox, strict, standard
		}
	}
	return filtered, yes, noSandbox, strict, standard
}

func Main() {
	if len(os.Args) < 2 {
		// A short start, not the full list. See quickstartText.
		fmt.Println(quickstartText())
		return
	}

	command := strings.ToLower(os.Args[1])
	nvxHome := GetHomeDir()

	if command == "help" && len(os.Args) >= 3 {
		if text := commandHelpText(strings.ToLower(os.Args[2])); text != "" {
			fmt.Print(text)
			return
		}
	}
	if len(os.Args) >= 3 && (os.Args[2] == "--help" || os.Args[2] == "-h") {
		if text := commandHelpText(command); text != "" {
			fmt.Print(text)
			return
		}
		if text := commandSummaryFromHelp(command); text != "" {
			fmt.Print(text)
			return
		}
	}

	switch command {
	case "version", "-v", "--version":
		fmt.Println("nvx version " + appVersion)
		return

	case "install", "i":

		if len(os.Args) < 3 {
			for _, pv := range projectVersionsOrExit("install") {
				LogInfo("Installing %s, as %s asks.", pv.spec, filepath.Base(pv.source))
				runInstall(pv.spec, nvxHome)
			}
			return
		}
		runInstall(os.Args[2], nvxHome)

	case "uninstall", "uni":
		if len(os.Args) < 3 {
			LogError("Please specify a version to uninstall. Example: nvx uninstall 18.16.0")
			os.Exit(1)
		}
		runUninstall(os.Args[2], nvxHome)

	case "use":
		useVersion := useVersionArg(os.Args[2:])
		if useVersion == "" {
			// The first declared runtime: each runtime's switch rewrites PATH
			// from the shell's current one, so a second would undo the first.
			pv := projectVersionsOrExit("use")[0]
			LogInfo("Using %s, as %s asks.", pv.spec, filepath.Base(pv.source))
			useVersion = pv.spec
		}
		os.Exit(runUse(useVersion, nvxHome, shellArgOrExit(os.Args[2:]), shellArgWasGiven(os.Args[2:])))

	case "default":
		if len(os.Args) < 3 {
			LogError("Please specify a version to set as default. Example: nvx default 20")
			os.Exit(1)
		}
		runDefault(os.Args[2], nvxHome)

	case "list", "ls":
		runList(nvxHome)

	case "list-remote", "ls-remote":
		filter := ""
		if len(os.Args) >= 3 {
			filter = os.Args[2]
		}
		runListRemote(filter)

	case "env":
		runEnv(shellArgOrExit(os.Args[2:]), nvxHome)

	case "auto":
		os.Exit(runAuto(nvxHome, shellArgOrExit(os.Args[2:])))

	case "import":
		source := "all"
		if len(os.Args) >= 3 {
			source = os.Args[2]
		}
		os.Exit(runImport(source, nvxHome))

	case "verify-install":
		if len(os.Args) < 3 {
			LogError("Usage: nvx verify-install <package> [package...]")
			os.Exit(1)
		}
		code, _ := runVerifyInstall(os.Args[2:], nvxHome)
		os.Exit(code)

	case "init-shims":
		if err := generateShims(nvxHome); err != nil {
			LogError("Failed to generate PATH shims: %v", err)
			os.Exit(1)
		}
		if cwd, err := os.Getwd(); err == nil {
			if root := findProjectRoot(cwd); root != "" {
				if err := generateProjectBinShims(root, nvxHome); err != nil {
					LogWarn("Failed to generate project bin shims: %v", err)
				} else {
					LogSuccess("Generated project bin shims in %s", projectBinDir(root, nvxHome))
				}
			}
		}
		// The real directory, not the default spelling of it. This printed
		// "~/.nvx/bin" whatever NVX_HOME said, so anyone running with it set --
		// scripts/sandbox-enforcement-windows.ps1 does, on every run -- was told
		// shims had gone somewhere they had not.
		LogSuccess("Generated PATH shims in %s", shimDirPath(nvxHome))

	case "policy":
		if len(os.Args) < 3 {
			LogError("Usage: nvx policy init | nvx policy check | nvx policy explain")
			os.Exit(1)
		}
		switch os.Args[2] {
		case "init":
			os.Exit(runPolicyInit(os.Args[3:], nvxHome))
		case "check":
			os.Exit(runPolicyCheck(os.Args[3:], nvxHome))
		case "explain":
			os.Exit(runPolicyExplain(os.Args[3:], nvxHome))
		default:
			LogError("Unknown policy subcommand: %s", os.Args[2])
			LogInfo("Valid subcommands: init, check, explain.")
			os.Exit(1)
		}

	case "shim":
		if len(os.Args) < 3 {
			LogError("Please specify a command to shim")
			os.Exit(1)
		}
		exitCode := runShim(os.Args[2], os.Args[3:], nvxHome)
		os.Exit(exitCode)

	case "cleanup":
		LogInfo("Cleaning up stale sandbox sessions...")
		removed, skipped := cleanupStaleSandboxes(nvxHome, 0)
		if skipped > 0 {
			LogInfo("Left %d sandbox session(s) alone because they are still running.", skipped)
		}
		if removed > 0 {
			LogInfo("Removed %d stale sandbox session(s).", removed)
		}
		// Staged supervisor copies from other nvx builds. Reclaimed here rather
		// than on the launch path, where deleting one could race a sandbox about
		// to execute it.
		pruneUnusedSupervisors(nvxHome)
		// What an install killed part-way left: staging directories, partial
		// downloads and locks whose process is gone.
		if n := sweepAbandonedInstalls(nvxHome); n == 1 {
			LogInfo("Removed 1 leftover from an interrupted install.")
		} else if n > 1 {
			LogInfo("Removed %d leftovers from an interrupted install.", n)
		}
		// Staged copies of commands from outside ~/.nvx/versions whose source
		// has since changed, on Windows.
		if copies := pruneStaleCommandCopies(nvxHome, 0); copies == 1 {
			LogInfo("Removed 1 outdated staged copy of a command.")
		} else if copies > 1 {
			LogInfo("Removed %d outdated staged copies of commands.", copies)
		}
		// Per-project AppContainer profiles, on Windows. Unbudgeted here, since
		// this is the command that asked for a full sweep; the same per-profile
		// rules still apply, so one held by a live session is left alone rather
		// than the whole sweep being abandoned because any session is running.
		// The automatic sweep after every contained command does the same work a
		// few profiles at a time.
		if pkgs := sweepOrphanedSandboxPackages(nvxHome, 0); pkgs > 0 {
			LogInfo("Removed %d unused sandbox package profile(s).", pkgs)
		}
		// Logs kept from failed runs, past the window in which anyone reads them.
		if logs := sweepRescuedLogs(nvxHome, 0); logs > 0 {
			LogInfo("Removed %d old rescued log folder(s) from failed runs.", logs)
		}
		LogSuccess("Sandbox cleanup complete.")

	case "doctor":
		for _, arg := range os.Args[2:] {
			if arg == "--help" || arg == "-h" {
				fmt.Print(commandHelpText(command))
				return
			}
		}
		os.Exit(runDoctor(nvxHome, doctorFixRequested(os.Args[2:])))

	case "report":
		os.Exit(runReport(os.Args[2:]))

	case "grants":
		if len(os.Args) < 3 {
			LogError("Usage: nvx grants list | nvx grants reset [--all]")
			os.Exit(1)
		}
		os.Exit(runGrants(os.Args[2:], nvxHome))

	case "trust":
		os.Exit(runTrust(os.Args[2:], nvxHome))

	case "allow-host":
		os.Exit(runAllowHost(os.Args[2:], nvxHome))

	case "audit":
		os.Exit(runAuditCommand(os.Args[2:], nvxHome))

	case "setup":
		// Removes what older versions granted. --undo and --all-drives are still
		// accepted. Anything unrecognised is refused: see parseSetupArgs.
		os.Exit(runSetupCommand(os.Args[2:], nvxHome))

	case "__landlock-exec":
		a, ok := parseSupervisorExecArgs(os.Args[2:])
		if !ok {
			LogError("Invalid __landlock-exec arguments")
			os.Exit(1)
		}
		os.Exit(runLandlockExecChild(a))

	// The control child for `nvx doctor`'s sandbox-launch check: start, and
	// exit. It runs INSIDE the AppContainer, so it must not touch anything the
	// sandbox denies -- no home, no network, no output. Exiting 0 is the whole
	// signal; the question being asked is only whether CreateProcess could
	// start a process in an AppContainer at all.
	case "__appcontainer-control":
		os.Exit(0)

	case "__appcontainer-exec":
		a, ok := parseSupervisorExecArgs(os.Args[2:])
		if !ok {
			LogError("Invalid __appcontainer-exec arguments")
			os.Exit(1)
		}
		os.Exit(runAppContainerExecChild(a))

	case "help", "-h", "--help":
		printHelp()

	default:
		// Direct nvx invocation of a wrapped command, e.g.
		// `nvx --no-sandbox npx wrangler login`. This is the explicit way to
		// disable isolation (a --no-sandbox smuggled through the PATH shim is
		// ignored). It also lets users run a wrapped command through nvx directly.
		if isShimCommand(command) {
			os.Exit(runShim(command, os.Args[2:], nvxHome))
		}
		if hint := projectBinCommandHint(command); hint != "" {
			LogError("Unknown command: %s", command)
			LogInfo("%s", hint)
			os.Exit(exitUsage)
		}
		if near := nearestCommand(command); near != "" {
			LogError("Unknown command: %s. Did you mean 'nvx %s'?", command, near)
			LogInfo("Run 'nvx help' for the full list.")
			os.Exit(exitUsage)
		}
		LogError("Unknown command: %s", command)
		printHelp()
		os.Exit(exitUsage)
	}
}

// projectVersionsOrExit is what `nvx install` and `nvx use` act on when given no
// version: what the working directory declares. With nothing declared it keeps
// the old usage error. Version files nvx does not read are named either way.
func projectVersionsOrExit(verb string) []projectVersion {
	cwd, _ := os.Getwd()
	noteIgnoredVersionFiles(cwd)
	specs := projectVersionSpecs(cwd)
	if len(specs) == 0 {
		LogError("Please specify a version to %s. Example: nvx %s 20", verb, verb)
		LogInfo("Or run it in a project that declares one in .nvmrc, .node-version, .bun-version or package.json engines.")
		os.Exit(1)
	}
	return specs
}

// isShimCommand reports whether name is a package manager / runtime command that
// nvx wraps (npm, npx, node, bun, ...).
func isShimCommand(name string) bool {
	for _, c := range allShimCommands() {
		if strings.EqualFold(c, name) {
			return true
		}
	}
	return false
}

// wantsHelp reports whether args ask for help. The top-level dispatcher answers
// `nvx <command> --help`; a subcommand that parses its own flags (`nvx policy
// init --help`) has to answer it itself, or it reports an unknown option.
func wantsHelp(args []string) bool {
	for _, a := range args {
		if a == "--help" || a == "-h" {
			return true
		}
	}
	return false
}

// commandSummaryFromHelp returns the entry `nvx help` lists for command, for a
// command with no page in commandHelpText, or "" when the list has none.
//
// `nvx install --help` printed help and `nvx list-remote --help` failed with
// "Unknown option", because only commands with a page were answered. Read out
// of helpText so the two cannot disagree.
func commandSummaryFromHelp(command string) string {
	var b strings.Builder
	inCommands, matched := false, false
	for _, line := range strings.Split(helpText(), "\n") {
		switch {
		case line == "Commands:":
			inCommands = true
			continue
		case !inCommands:
			continue
		case strings.TrimSpace(line) == "":
			inCommands = false
			continue
		case strings.HasPrefix(line, "   "):
			// A continuation of the entry above.
			if matched {
				b.WriteString(line + "\n")
			}
			continue
		}
		names := strings.TrimSpace(line)
		if i := strings.Index(names, "  "); i >= 0 {
			names = names[:i]
		}
		matched = false
		for _, name := range strings.Split(names, ", ") {
			if f := strings.Fields(name); len(f) > 0 && f[0] == command {
				matched = true
			}
		}
		if matched {
			b.WriteString(line + "\n")
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "nvx " + command + "\n\n" + b.String() + "\nRun 'nvx help' for every command.\n"
}

func commandHelpText(command string) string {
	switch command {
	case "setup":
		return setupHelpText
	case "install", "i":
		return "nvx install <[runtime@]version>\n\nDownload and install a runtime version. A bare version installs Node.js\n(e.g. 20, lts, latest, 20.11.0); prefix another runtime with '@'\n(e.g. bun@1.2, bun).\n"
	case "uninstall", "uni":
		return "nvx uninstall <[runtime@]version>\n\nRemove an installed runtime version. Refuses to remove the active shell\nversion or global default.\n"
	case "use":
		return "nvx use <[runtime@]version> [--shell=<powershell|bash|zsh|fish|cmd>]\n\nEmit shell commands that switch the current terminal session to the\nrequested runtime version (defaults to Node.js for a bare version).\n"
	case "default":
		return "nvx default <[runtime@]version>\n\nSet the global default version link for a runtime.\n"
	case "env":
		return "nvx env [--shell=<powershell|bash|zsh|fish|cmd>]\n\nPrint shell integration code. Installers normally add this to your shell profile.\n"
	case "auto":
		return "nvx auto [--shell=<powershell|bash|zsh|fish|cmd>]\n\nDetect .nvmrc, .node-version, .bun-version, or package.json (engines or volta) and switch the current shell when needed.\n"
	case "verify-install":
		return "nvx verify-install <package> [package...]\n\nInternal security verifier used by shims. Checks policy blocklists, typosquatting, install scripts, release age, and OSV vulnerabilities.\n"
	case "policy":
		return `nvx policy init [--global] [--project] [--force]
nvx policy check [--format=json] [--online]
nvx policy explain

init creates a global or project .nvx policy file. The global file lists
every setting with its default, including isolation.level ("standard" or
"strict") -- standard contains installs and ad-hoc tool runs; strict also
contains your own code. Override per-invocation with nvx --strict/--standard.
The project file sets nothing until you add to it, so it never loosens the
global policy.

check is the CI gate: it evaluates this project against the policy in force and
exits with a distinct code per failure class, documented in docs/exit-codes.md.
It never prompts, and it makes no network request unless --online is passed,
which adds the OSV vulnerability scan and the release-age window.

explain prints each setting's effective value and where it came from, which is
how to find out why a setting in your own .nvx-policy.json is not applying.

A global policy can set "enforced": true, which makes it an organisation
baseline: a project file may then make a setting stricter, and one that loosens
a setting is refused rather than prompted for.
`
	case "init-shims":
		return "nvx init-shims\n\nGenerate PATH shims in ~/.nvx/bin and project-bin shims for node_modules/.bin when run in a Node project.\nA link or launcher in ~/.nvx/bin that stands in for a shim, such as one an old\n`corepack enable` left there, is removed and named.\n"
	case "shim":
		return "nvx shim <cmd> [args...]\n\nInternal shim router used by generated command wrappers.\n"
	case "cleanup":
		return `nvx cleanup

Reclaim disk from interrupted runs now, rather than waiting.

You should not need this. Every nvx run already reclaims a few abandoned
sandbox profiles after the command finishes, skipping any whose owning process
is still alive. This does the same thing without a limit, and additionally
prunes staged sandbox supervisors from other nvx builds -- which is not done
automatically, because a supervisor another nvx has staged but not yet executed
cannot be told apart from an unused one.
`
	case "doctor":
		return "nvx doctor [--fix]\n\nCheck that ~/.nvx/bin is first on PATH so nvx intercepts node/npm/npx/bun.\nAlso reports files in ~/.nvx/bin that are not nvx's shims, and shims that run an\nolder nvx. It changes no shim and no PATH without --fix.\n\n--fix  Regenerate the shims, and repair a shadowed persistent PATH (Windows).\n       That edits your user PATH, so nvx does not do it unless you ask.\n"
	case "report":
		return `nvx report [--out=FILE]

Collect what someone else would need to diagnose a problem into a single file:
nvx's version, whether the shims are intercepting, the policy in effect, and the
tail of ~/.nvx/audit.log and ~/.nvx/debug.log.

Nothing is uploaded. nvx has no uploader; this writes a file for you to read and
send yourself.

For the fullest picture, reproduce the problem with NVX_DEBUG=1 set first. That
records everything nvx prints to ~/.nvx/debug.log, which is otherwise lost when
the terminal scrolls. Unlike audit.log, those lines are rendered, so they can
contain paths, hostnames and package names -- read the report before sharing it.

--out=FILE  Write here instead of nvx-report-<timestamp>.txt
`
	case "audit":
		return `nvx audit [--runs] [--failures] [--summary] [--limit=N] [--all]

Show what nvx has recorded locally in ~/.nvx/audit.log. Nothing is ever sent
anywhere.

Security decisions -- egress denials, grants, policy pins -- are always
recorded. Per-run records (what ran, whether it was contained, why not, exit
code, duration, warnings) are a debugging aid and are OFF by default. Turn them
on for a session with NVX_TRACE=1.

--summary   Counts instead of lines: how often runs were contained, why not
            when they were not, and which warnings keep firing.

nvx audit export [--since <when>] [--event <name>] [--format json|jsonl|csv]
                 [--out <path>]

Export the same records for something other than a terminal to read: a
compliance review, a log pipeline, a spreadsheet. --since takes an RFC3339
timestamp or a duration back from now (7d, 2w, 12h); --event repeats to select
several event types; the default format is jsonl and the default destination is
stdout. The field set is documented as a contract in docs/audit-log.md.

A line that cannot be parsed is reported and the command exits non-zero, having
exported and counted everything that could be read.
`
	case "grants":
		return "nvx grants list\nnvx grants reset [--all]\n\nInspect or forget the approve-once grants recorded for the current project\n(or every project, with --all): egress hosts recorded by older nvx versions,\ntrusted tools, and trusted project policy files. Grants live under ~/.nvx/grants, never in the project.\n\nOn Windows, reset also puts back the permissions of the .env files nvx hid\nfrom the sandbox.\n"
	case "trust":
		return `nvx trust [<policy-file> [--hash <hash>]]
nvx trust --tool <name>

Record a decision nvx does not take at a prompt. A project policy file that
loosens nvx's settings, or a tool asking for a persistent profile, makes nvx
refuse the command, exit 77 and print the nvx trust line that allows it. Run
that line yourself, in your own terminal, in the folder it names.

With a file, trust that file at its current content, wherever it applies,
including the workspace packages below it. With no file, trust every project
policy file here that loosens settings and is not trusted yet. Each one's
loosened settings are printed. A file that changes is refused again until it
is trusted again.

--hash <hash>  Trust the file only if it still has the content the refusal
               showed. The line nvx prints carries it.
--tool <name>  Let that tool keep a persistent profile in this project, so its
               logins and settings last between runs. It is still contained.

nvx grants list shows what is trusted, and nvx grants reset, in the folder
that holds the file, forgets it. NVX_TRUST_YES=true approves the same things
without this command, for every run started from that environment.

An automated agent must not run this itself. It should ask the person it works
for.
`
	case "allow-host":
		return `nvx allow-host [--remove] <host[:port]> [--project | --global]

Let contained commands reach a host, by adding it to
isolation.network.allow_hosts. The port defaults to 443, and host:* allows
every port. nvx refuses a host the allowlist does not name, and prints this
command for it. It does not ask.

--remove   Undo it. Takes the host out of isolation.network.allow_hosts again,
           from the same file. A file that was trusted stays trusted.
--project  The default. The nearest .nvx-policy.json in this project, created
           when there is none. Adding a host loosens that file, so nvx trusts
           the result for this project. It refuses when the file loosens other
           settings that are not trusted yet.
--global   ~/.nvx/policy.json, for every project.

An automated agent must not run this itself. It should ask the person it works
for.
`
	}
	return ""
}

// defaultShell guesses the shell that will evaluate nvx's output, when none is
// named.
//
// On Windows it used to answer "powershell" unconditionally, so `nvx use 20` in
// Git Bash emitted PowerShell assignments that bash cannot evaluate. Nothing
// applied, `node -v` was unchanged, and nvx still printed "Now using Node.js
// v20" -- a success message for something that did not happen. Auto-switch on
// `cd` never fired there either.
//
// On Windows the process that started nvx is asked first. MSYSTEM and SHELL are
// inherited by every child, so a cmd.exe opened from Git Bash still has MSYSTEM
// set and was handed POSIX `export` lines it cannot run. With no recognisable
// parent, MSYSTEM (set by Git Bash and MSYS2 and by little else) and then a SHELL
// naming bash, zsh or fish are the fallback. Elsewhere SHELL is the only signal:
// fish and zsh are named by it, and anything else keeps the bash syntax. zsh is
// the macOS default login shell, and a zsh user was told to add the integration
// to ~/.bashrc, where `nvx doctor --fix` put it too. All of it is heuristic, and
// `--shell=` still overrides, which is what the shell integration snippets pass.
func defaultShell() string {
	if runtime.GOOS != "windows" {
		return posixShellFromEnv(os.Getenv("SHELL"))
	}
	if sh := shellForParentExe(parentShellExe()); sh != "" {
		return sh
	}
	if os.Getenv("MSYSTEM") != "" {
		return "bash"
	}
	sh := strings.ToLower(os.Getenv("SHELL"))
	switch {
	case strings.Contains(sh, "bash"):
		return "bash"
	case strings.Contains(sh, "zsh"):
		return "zsh"
	case strings.Contains(sh, "fish"):
		return "fish"
	}
	return "powershell"
}

// posixShellFromEnv names the shell a SHELL value points at, for the platforms
// where that variable is the only signal. Anything that is not fish or zsh gets
// the bash syntax.
func posixShellFromEnv(shellVar string) string {
	switch filepath.Base(shellVar) {
	case "fish":
		return "fish"
	case "zsh":
		return "zsh"
	}
	return "bash"
}

// shellForParentExe maps the file name of the process that started nvx to the
// shell syntax it reads, or "" when it is not a shell nvx knows.
func shellForParentExe(name string) string {
	switch strings.ToLower(name) {
	case "cmd.exe":
		return "cmd"
	case "powershell.exe", "pwsh.exe":
		return "powershell"
	case "bash.exe":
		return "bash"
	case "zsh.exe":
		return "zsh"
	case "fish.exe":
		return "fish"
	}
	return ""
}

// useVersionArg picks the version out of `nvx use` arguments: the first one
// that is neither a flag, the value of --shell, nor a shell name parseShellArg
// reads. `nvx use --shell bash 20` took "bash" as the version.
func useVersionArg(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--shell" {
			i++
			continue
		}
		// `nvx use --lts`, as nvm spells it, is a version and not a flag.
		if arg == "--lts" || strings.HasPrefix(arg, "--lts=") {
			return arg
		}
		if strings.HasPrefix(arg, "-") || knownShells[strings.ToLower(arg)] {
			continue
		}
		return arg
	}
	return ""
}

// parseShellArg extracts the target shell from trailing command arguments.
// It accepts "--shell=bash", "--shell bash", and a bare positional "bash".
// shellArgWasGiven reports whether --shell was passed explicitly.
//
// parseShellArg falls back to defaultShell(), so its result cannot answer "did
// someone ask for machine-readable output". The shell integration always passes
// --shell, so this is how `nvx use` tells being invoked by the integration --
// where its output really is evaluated -- from being run straight from a prompt,
// where it is not.
func shellArgWasGiven(args []string) bool {
	for i, arg := range args {
		if strings.HasPrefix(arg, "--shell=") && strings.TrimPrefix(arg, "--shell=") != "" {
			return true
		}
		if arg == "--shell" && i+1 < len(args) {
			return true
		}
	}
	return false
}

// knownShells are the shells nvx can emit for. An explicit --shell naming
// anything else is an error: every emitter's default branch is PowerShell, so
// `--shell=fish` used to print PowerShell assignments for fish to evaluate.
var knownShells = map[string]bool{"powershell": true, "pwsh": true, "bash": true, "zsh": true, "fish": true, "cmd": true}

func parseShellArg(args []string) (string, error) {
	explicit := func(v string) (string, error) {
		v = strings.ToLower(strings.TrimSpace(v))
		if !knownShells[v] {
			return "", fmt.Errorf("unknown shell %q: use powershell, pwsh, bash, zsh, fish or cmd", v)
		}
		return v, nil
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "--shell=") {
			if v := strings.TrimPrefix(arg, "--shell="); v != "" {
				return explicit(v)
			}
		} else if arg == "--shell" && i+1 < len(args) {
			return explicit(args[i+1])
		} else if !strings.HasPrefix(arg, "-") {
			if knownShells[strings.ToLower(arg)] {
				return strings.ToLower(arg), nil
			}
		}
	}
	return defaultShell(), nil
}

// shellArgOrExit is parseShellArg for the command dispatch: an unknown shell is
// a usage error, not a guess.
func shellArgOrExit(args []string) string {
	shell, err := parseShellArg(args)
	if err != nil {
		LogError("%v", err)
		os.Exit(2)
	}
	return shell
}

func printHelp() {
	fmt.Println(helpText())
}

// helpText is separated from printing so a test can compare it against the same
// list in README.md. The two are hand-maintained copies and had already drifted:
// the README was missing doctor, grants, import, setup and shim.
func helpText() string {
	return `nvx - Runs npm install and npx in an OS sandbox, and manages Node.js and Bun versions

Usage:
  nvx <command> [arguments]

Runtimes: Node.js and Bun. A bare version means Node.js (nvm-compatible);
name another runtime before an '@' (e.g. bun@1.2).

Commands:
  install <[rt@]version>   Download and install a runtime version (e.g. 20, lts, bun@1.2)
  uninstall <[rt@]version> Remove an installed runtime version
  use <[rt@]version>       Switch the current terminal session to a runtime version
  default <[rt@]version>   Set the global default for a runtime (creates a link)
  list, ls                 List installed runtimes and versions
  list-remote, ls-remote   List Node.js versions on nodejs.org or NVX_NODE_MIRROR
  env [--shell=<type>]     Print shell integration script (powershell, bash, zsh, fish, cmd)
  auto [--shell=<type>]    Auto-switch runtimes from .nvmrc / .node-version /
                           .bun-version / package.json (engines, volta)
  verify-install <pkgs>    Verify package safety before installing (called by wrappers)
  init-shims               Generate PATH shims in ~/.nvx/bin (and project bin shims in a project)
  policy init              Scaffold ~/.nvx/policy.json and/or .nvx-policy.json
  policy check             Check this project against the policy in force, with a
                           distinct exit code per failure class, for CI
  policy explain           Show each setting's effective value and where it came from
  shim <cmd> [args]        Internal shim router for package managers
  cleanup                  Reclaim disk from interrupted runs now (rarely needed;
                           every run reclaims some automatically)
  setup                    (Windows, Administrator) Remove what older nvx versions
                           left: drive-root and Users-folder access for the
                           sandbox, the loopback exemption, and lost permission
                           protection on C:\Users and your profile. nvx no
                           longer adds any of these. With nothing to fix it
                           says so.
  doctor [--fix]           Check that nvx intercepts node/npm/npx on PATH (--fix repairs)
  trust [<policy-file>]    Trust this project's policy file that loosens settings.
                           nvx refuses to run under it until you do, and never asks
  trust --tool <name>      Let a tool keep a persistent profile in this project
  allow-host <host[:port]> Let contained commands reach a host. Adds it to this
                           project's policy file and trusts that file, or to
                           ~/.nvx/policy.json with --global. --remove undoes it
  grants list              Show this project's egress hosts (from older nvx), trusted tools, and policy pins
  grants reset [--all]     Forget this project's grants (or every project's, with --all);
                           on Windows, put back the permissions of hidden .env files
  audit [--summary]        Review the local record of past runs and security decisions
  audit export             Export that record as json, jsonl or csv, filtered by
                           time and event, for a compliance pipeline
  report [--out=FILE]      Collect version, interception, policy and logs into one file
  import [nvm|fnm|volta]   Import Node.js versions already installed via nvm, fnm, or volta
                           (defaults to scanning all three)
  version, -v              Print version info
  help [command]           Show this list, or detail for one command

Options:
  --shell=<type>         Specify shell type: 'powershell', 'bash', 'zsh', 'fish', 'cmd'
  --no-sandbox           Disable sandbox for this shim invocation. Must come
                         BEFORE the command; ignored if passed to it
  --standard             Force standard containment, overriding a project's
                         strict policy. Must come BEFORE the command
  --strict               Contain your own code too (not just installs/ad-hoc
                         tools). Must come BEFORE the command, like the two
                         above; after it, the flag belongs to the command
  --expose <in>[:<host>] (Windows, Linux) Publish a port a server inside the
                         sandbox listens on, so the host can reach it. The two
                         numbers must differ. Omit the host port to have one
                         picked and printed. Must come BEFORE the command
  --connect <host>[:<in>]  Let the sandbox reach ONE service already
                         running on your machine, over a tunnel nvx dials. The
                         two numbers must differ; the in-sandbox one is printed
                         and set as NVX_CONNECT_<host>. Must come BEFORE the
                         command
  --filesystem-provider=<name>  Override isolation.filesystem.provider
                         (native | docker | sandbox-exec). Passed TO the command:
                         nvx npm --filesystem-provider=...
  -y, --yes              Approve the pre-install checks without asking. Must come
                         BEFORE the command. After it, it is the command's own
                         flag. Never widens the sandbox. Ignored in agent mode
  -q, --quiet            Suppress success/info messages (errors and warnings still print)
  --verbose              Show what nvx is doing on the way: checks, session ids, permission work
  --agent-mode           Never ask. Refuse whatever would need an answer, say why
                         and what a person can do, and exit 77. Also hides
                         success/info messages, like -q. Approves nothing, and
                         -y and NVX_YES approve no check while it is on. Must
                         come BEFORE the command, or set NVX_AGENT_MODE=1

Environment:
  NVX_VERBOSE=1          Same as --verbose, for every run in this shell
  NVX_TRACE=1            Record one line per run in ~/.nvx/audit.log for
                         'nvx audit'. Off by default; a local debugging aid
  NVX_DEBUG=1            Record everything nvx prints in ~/.nvx/debug.log, for
                         'nvx report'. Off by default. These lines are rendered,
                         so they can contain paths and package names
  NVX_YES=true           Same as -y, for everything started from this
                         environment, through the shims too
  NVX_AGENT_MODE=1       Same as --agent-mode
  NVX_NONINTERACTIVE=1   Deny every prompt instead of asking, so a run that
                         needs approval fails rather than waits
  NVX_TRUST_YES=true     Approve every request to widen the sandbox: a project
                         policy that loosens settings, a host the allowlist does
                         not name, a persistent tool profile. nvx never asks
                         about these, so this hands the decision to whatever
                         sets the environment. -y and --agent-mode do not
  NVX_HOME=<dir>         Use a different nvx home instead of ~/.nvx
  NVX_NODE_MIRROR=<url>  Fetch Node.js from this mirror instead of
                         https://nodejs.org/dist. NVM_NODEJS_ORG_MIRROR and
                         FNM_NODE_DIST_MIRROR are read too. A mirror is
                         trusted as nodejs.org is
  HTTPS_PROXY=<url>      Your own proxy. Contained connections the allowlist
                         permits go through it (or HTTP_PROXY), apart from
                         NO_PROXY hosts
  NO_COLOR=1           No colour codes in output. They are also left out
                         whenever the output is not a terminal

Examples:
  nvx install lts
  nvx install bun@1.2
  nvx use 20.11.0
  nvx use bun@1.2`
}

// UI Logging helpers (stderr)
func LogSuccess(format string, a ...interface{}) {
	debugCapture("success", fmt.Sprintf(format, a...))
	if quietFlag {
		return
	}
	fmt.Fprintf(os.Stderr, paint("32", "✔")+" "+format+"\n", a...)
}

func LogInfo(format string, a ...interface{}) {
	debugCapture("info", fmt.Sprintf(format, a...))
	if quietFlag {
		return
	}
	fmt.Fprintf(os.Stderr, paint("36", "ℹ")+" "+format+"\n", a...)
}

// LogDetail is what nvx is doing on the way to the result -- a check starting,
// a session id, permission work it skipped -- for someone who asked to see it
// with --verbose or NVX_VERBOSE=1. Off by default.
//
// A contained `npm install` printed ten lines of this before npm said anything,
// and a plain `node x.js` announced on every run that it was not sandboxed. The
// user wanted the terminal back. The line that stays on LogInfo is the one that
// changes what a person should expect: that the command IS sandboxed. Warnings
// and errors are not affected by either flag.
func LogDetail(format string, a ...interface{}) {
	// Captured even when not shown: --verbose detail is exactly what someone
	// debugging afterwards wants, and NVX_DEBUG is the request for it.
	debugCapture("detail", fmt.Sprintf(format, a...))
	if quietFlag || !verboseFlag {
		return
	}
	fmt.Fprintf(os.Stderr, paint("36", "ℹ")+" "+format+"\n", a...)
}

func LogWarn(format string, a ...interface{}) {
	// The FORMAT STRING is recorded, never the rendered text.
	//
	// Recording the rendered text put a live password in ~/.nvx/audit.log:
	// `nvx npm install https://deploy:s3cr3t@git.internal/pkg.git` reaches
	// LogWarn("Proceeding without registry metadata checks for %s.", pkgName),
	// and %s is the URL. run_trace.go goes to some trouble to keep argv out of
	// the log and this was the back door straight past it.
	//
	// The template is developer-authored and fixed at compile time, so it cannot
	// carry runtime data -- which is also what aggregation wants, since the same
	// warning about different packages is one recurring warning.
	// TestEveryLogWarnUsesALiteralFormat pins the invariant this relies on.
	recordWarning(format)
	// The RENDERED text goes to the debug capture, which is a different file
	// with a different contract -- see debug_log.go. audit.log still gets the
	// template alone, so the password that motivated that rule never reaches it.
	debugCapture("warn", fmt.Sprintf(format, a...))
	fmt.Fprintf(os.Stderr, paint("33", "⚠")+" "+format+"\n", a...)
}

func LogError(format string, a ...interface{}) {
	debugCapture("error", fmt.Sprintf(format, a...))
	fmt.Fprintf(os.Stderr, paint("31", "✘")+" "+format+"\n", a...)
}

// LogRefusalDetail carries the rest of a refusal: why nvx declined, and what to
// do instead. Printed like LogInfo and, like LogError above it, unaffected by
// -q.
//
// These lines were LogInfo, which -q suppresses. So `nvx -q npm install -g`
// printed "nvx refused: global installs can't run inside the sandbox" and
// nothing else -- no consequence, no alternative, and for an automated caller
// no instruction to tell the person what the trade is. -q means "do not narrate
// progress", not "hide why I would not do this"; a refusal has no progress to
// narrate, and the part that gets dropped is the only part that is actionable.
//
// Deliberately separate from LogInfo rather than a flag on it: the distinction
// is not verbosity, it is whether a line is part of an error. Warnings and
// errors already ignore both flags for the same reason.
func LogRefusalDetail(format string, a ...interface{}) {
	debugCapture("info", fmt.Sprintf(format, a...))
	fmt.Fprintf(os.Stderr, paint("36", "ℹ")+" "+format+"\n", a...)
}

func CompareVersions(v1, v2 string) int {
	v1Clean := strings.TrimPrefix(strings.ToLower(v1), "v")
	v2Clean := strings.TrimPrefix(strings.ToLower(v2), "v")

	parts1 := strings.Split(v1Clean, ".")
	parts2 := strings.Split(v2Clean, ".")

	for i := 0; i < 3; i++ {
		var p1, p2 int
		if i < len(parts1) {
			if n, err := strconv.Atoi(parts1[i]); err == nil {
				p1 = n
			}
		}
		if i < len(parts2) {
			if n, err := strconv.Atoi(parts2[i]); err == nil {
				p2 = n
			}
		}
		if p1 > p2 {
			return 1
		}
		if p1 < p2 {
			return -1
		}
	}
	return 0
}

func getLatestLocal(versions []string) string {
	if len(versions) == 0 {
		return ""
	}
	latest := versions[0]
	for _, v := range versions[1:] {
		if CompareVersions(v, latest) > 0 {
			latest = v
		}
	}
	return latest
}

func resolveLocalVersion(provider RuntimeProvider, query string, nvxHome string) (string, error) {
	versions, err := provider.ListLocal(nvxHome)
	if err != nil {
		return "", err
	}
	if len(versions) == 0 {
		return "", noVersionsInstalled{runtime: provider.Name()}
	}

	query = strings.TrimSpace(strings.ToLower(query))
	// `node` and `stable` are nvm's names for the newest version, and .nvmrc
	// files carry them. Only Node reads them: they are not words another runtime
	// has promised to mean this.
	if query == "latest" || query == "current" || (provider.Name() == "node" && isLatestAlias(query)) {
		return getLatestLocal(versions), nil
	}

	// "lts" resolved only against the download list, so `nvx install lts` worked
	// and `nvx use lts` then said "no installed version matches query 'lts'" about
	// the version it had just put on disk. `use latest` worked throughout, which
	// is what made the asymmetry obvious.
	if isLTS, codename := parseLTSQuery(query); isLTS {
		if err := ltsOffsetError(query); err != nil {
			return "", err
		}
		lts := ltsVersionsAmong(provider, versions, nvxHome)
		if codename != "" {
			lts = filterByLTSCodename(nvxHome, lts, codename)
			if len(lts) == 0 {
				return "", fmt.Errorf("no installed version is the %q LTS line; "+
					"install it with 'nvx install lts/%s', or name the version you want", codename, codename)
			}
		}
		if len(lts) == 0 {
			return "", fmt.Errorf("no installed version is known to be LTS; " +
				"install one with 'nvx install lts', or name the version you want")
		}
		return getLatestLocal(lts), nil
	}

	// A bare LTS codename (`iron`), as `nvx install iron` already accepts, when an
	// installed version is that line.
	if provider.Name() == "node" {
		if named := filterByLTSCodename(nvxHome, versions, query); len(named) > 0 {
			return getLatestLocal(named), nil
		}
	}

	// Anything else is a version expression, which covers an exact version, a
	// partial one, and a range. It used to be an exact match followed by a string
	// prefix compare, so a package.json asking for ">=18 <25" matched nothing at
	// all and nvx went off to download 18 -- with 20, 22 and 24 already installed.
	if resolved, err := highestMatching(query, versions); err == nil {
		return resolved, nil
	} else if isUnsupportedRange(err) {
		// Say what could not be read rather than reporting it as "not installed",
		// which sends the reader looking for a missing download.
		return "", err
	}

	return "", noMatchingVersion{msg: fmt.Sprintf("no installed version matches query '%s'", query)}
}

func getGlobalDefaultVersion(nvxHome string) string {
	currentLink := currentLinkPath(nvxHome)
	target, err := os.Readlink(currentLink)
	if err != nil {
		return ""
	}
	return filepath.Base(target)
}

func getOS() string {
	if runtime.GOOS == "windows" {
		return "win"
	}
	return runtime.GOOS
}

func getExtension() string {
	if runtime.GOOS == "windows" {
		return "zip"
	}
	return "tar.gz"
}

// requireRuntimeVersion stops a spec whose "@" has nothing after it.
//
// parseRuntimeSpec used to turn a trailing "@" into "latest", so `nvx install
// node@` downloaded the newest release there was. A bare "node@" is a line that
// lost its version, not a request for latest -- `nvx install node` already means
// that.
func requireRuntimeVersion(query, version string) {
	if strings.TrimSpace(version) == "" {
		LogError("No version given in %q. Put the version after the '@' (e.g. node@22), or drop the '@' for the latest.", query)
		os.Exit(1)
	}
	// `deno@1` is a runtime nvx does not manage, and used to be answered with
	// "deno@1 is not a version number".
	if name := unknownRuntimeIn(query); name != "" {
		LogError("nvx has no runtime called %q. It manages %s.", name, runtimeNamesForMessage())
		LogInfo("Use a version alone for Node.js (nvx install 22), or name a runtime nvx manages (bun@1.2).")
		os.Exit(1)
	}
	// Said before anything is looked up or offered for download.
	if err := ltsOffsetError(version); err != nil {
		LogError("%v", err)
		os.Exit(1)
	}
}

// unknownRuntimeIn returns the runtime named in a spec such as "deno@1" when nvx
// does not manage it, and "" for every other spec.
func unknownRuntimeIn(query string) string {
	name, _, ok := strings.Cut(strings.TrimSpace(query), "@")
	if !ok || name == "" {
		return ""
	}
	if _, known := Providers[strings.ToLower(name)]; known {
		return ""
	}
	return name
}

// runtimeNamesForMessage lists the runtimes nvx manages, such as "Node.js and Bun".
func runtimeNamesForMessage() string {
	var names []string
	for _, name := range orderedRuntimeNames() {
		names = append(names, runtimeDisplayName(name))
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func runInstall(query string, nvxHome string) {
	provider, version := parseRuntimeSpec(query)
	requireRuntimeVersion(query, version)
	err := provider.Install(version, nvxHome)
	if err != nil {
		LogError("Installation failed: %v", err)
		// A version that does not exist is the one install failure with an obvious
		// next move, and nvx did not name it: "no release found matching query: 99"
		// leaves someone guessing at what is valid.
		if errors.Is(err, errNoReleaseFound) {
			LogInfo("Run 'nvx list-remote' to see what %s versions exist, or install a major line like 22, or 'lts'.",
				runtimeDisplayName(provider.Name()))
		}
		os.Exit(1)
	}
	// The shims are what make `node` run through nvx at all, and a home that
	// got its nvx binary some other way (a Dockerfile, a CI cache) has none.
	ensureShims(nvxHome)
	// Do the sandbox's read/execute grant on the new tree now, where a second is
	// invisible next to the download, rather than in front of someone's first
	// contained command. Best-effort; the launch still does it if this did not.
	//
	// Resolved against what is now on disk, not against the query. `nvx install
	// 22` installs v22.23.2, and a first version of this passed "22" straight
	// through, looked for a directory of that name, found nothing and returned
	// silently -- an optimisation that never once ran, which is exactly the kind
	// of quiet no-op this project removed from the policy struct this morning.
	if installed, rerr := resolveLocalVersion(provider, version, nvxHome); rerr == nil {
		pregrantRuntimeForSandbox(nvxHome, provider.Name(), installed)
		noteDefaultAfterInstall(provider, installed, nvxHome)
	} else {
		LogDetail("Could not tell which version %q installed (%v); the first contained command will grant it.", version, rerr)
	}
}

// noteDefaultAfterInstall makes the first installed version of a runtime its
// default, and otherwise says how to switch to the one just installed.
//
// With no default and no `nvx use` in effect the shim has no version to run, so
// `node` ran an unrelated system node or failed with "Could not find real
// executable for node" and no hint (measured 2026-10-01, clean home).
func noteDefaultAfterInstall(provider RuntimeProvider, installed, nvxHome string) {
	name := provider.Name()
	display := runtimeDisplayName(name)
	link := runtimeCurrentLinkPath(nvxHome, name)
	spec := installed
	if name != "node" {
		spec = name + "@" + installed
	}
	// Stat follows the link, so a default whose version was deleted counts as none.
	if _, err := os.Stat(link); err != nil {
		if err := CreateLink(link, filepath.Join(nvxHome, "versions", name, installed)); err != nil {
			LogWarn("Could not make %s the default %s version: %v", installed, display, err)
			LogInfo("Set it yourself with: nvx default %s", spec)
			return
		}
		LogSuccess("%s %s is now the default %s version, because it is the first one installed.", display, installed, display)
		return
	}
	if getGlobalDefaultVersionFor(nvxHome, name) != installed {
		LogInfo("To use %s in this shell run 'nvx use %s'. To make it the default for new shells run 'nvx default %s'.", installed, spec, spec)
	}
}

func runUninstall(query string, nvxHome string) {
	provider, version := parseRuntimeSpec(query)
	requireRuntimeVersion(query, version)
	err := provider.Uninstall(version, nvxHome)
	if err != nil {
		LogError("Uninstallation failed: %v", err)
		os.Exit(1)
	}
	pruneDirectRuntimeDirs(nvxHome)
}

// runUse returns the process exit code rather than exiting, so a test can hold
// it to what it reports.
func runUse(query string, nvxHome string, shell string, viaIntegration bool) int {
	provider, version := parseRuntimeSpec(query)
	requireRuntimeVersion(query, version)
	display := runtimeDisplayName(provider.Name())
	resolvedVer, err := resolveLocalVersion(provider, version, nvxHome)
	if isUnsupportedRange(err) {
		// An expression nvx cannot read is not a missing version, and offering to
		// download it would just fail somewhere less obvious.
		LogError("%v", err)
		return 1
	}
	if err != nil {
		if agentModeFlag {
			LogWarn("%s %s is not installed. Run nvx install explicitly before switching.", display, version)
			return exitRefused
		}
		// Looked up before offering. `nvx use 99` offered to download and
		// install Node.js 99, which does not exist, and only the install that
		// followed said so.
		if _, rerr := provider.ResolveVersion(version); errors.Is(rerr, errNoReleaseFound) {
			LogError("%s %s is not installed, and no published release matches it.", display, version)
			LogInfo("Run 'nvx list-remote' to see what %s versions exist.", display)
			return 1
		}
		promptMsg := fmt.Sprintf("%s %s is not installed. Would you like to download and install it now?", display, version)
		if PromptYesNo(promptMsg) {
			if instErr := provider.Install(version, nvxHome); instErr != nil {
				LogError("Installation failed: %v", instErr)
				return 1
			}
			resolvedVer, err = resolveLocalVersion(provider, version, nvxHome)
			if err != nil {
				LogError("Failed to resolve newly installed version: %v", err)
				return 1
			}
		} else {
			LogError("Could not find installed version matching '%s': %v", version, err)
			if agentModeFlag {
				// --agent-mode refused to ask, and a refusal exits 77.
				return exitRefused
			}
			return 1
		}
	}

	resolvedVer = preferDefaultInRange(provider, version, resolvedVer, nvxHome)
	ensureShims(nvxHome)
	targetDir := filepath.Join(nvxHome, "versions", provider.Name(), resolvedVer)
	// Only when something is going to read it. See shouldPrintShellEnv: to a
	// person at a terminal this is 6,000 characters of PATH with the sentence
	// that matters printed underneath it.
	if shouldPrintShellEnv(viaIntegration) {
		emitSessionEnv(shell, nvxHome, targetDir)
	}

	// Only claim the switch happened if something is going to act on it.
	//
	// `nvx use` prints the environment for the shell to evaluate; without the
	// integration loaded, that output goes to the terminal and nothing changes --
	// and nvx said "Now using Node.js v22.23.2 in this terminal." anyway. Paired
	// with a shell where the integration silently failed to load, a user can be
	// told the version switched, repeatedly, while `node -v` never moves.
	//
	// The integration exports NVX_SHELL_INTEGRATION, so its presence is the
	// question "will this be evaluated". A --shell argument means nvx was invoked
	// BY the integration, which answers the same question.
	//
	// cmd.exe has no integration to load. Its one way in is the for loop in
	// evalHint, which reads nvx's output through a pipe, so a piped stdout there
	// is the loop and not a person.
	evaluated := viaIntegration || os.Getenv("NVX_SHELL_INTEGRATION") != ""
	if shell == "cmd" && !stdoutIsTerminal() {
		evaluated = true
	}
	if !evaluated && shell == "cmd" {
		LogWarn("%s %s is installed, but this window is unchanged. cmd.exe cannot be switched by a program.",
			display, resolvedVer)
		LogInfo("Commands that run through nvx already use the version your project's .nvmrc or package.json asks for.")
		LogInfo("To set the version that new windows start on:  nvx default %s", version)
		LogInfo("To switch only this window:  %s", evalHint(shell, version))
		return 1
	}
	if !evaluated {
		LogWarn("%s %s is installed, but this shell is unchanged: nothing is loading nvx's environment here.",
			display, resolvedVer)
		LogInfo("Load the shell integration once and it switches by itself from then on:")
		LogInfo("  %s", shellIntegrationHint(shell))
		LogInfo("Or, for this shell only:  %s", evalHint(shell, version))
		// Nothing changed, so this is not success. `nvx use 22 && npm test`
		// carried on with the wrong runtime while this exited 0 -- the same
		// silent-failure shape `nvx auto` had. Through the integration, which
		// always passes --shell, the switch is evaluated and this branch is
		// never reached.
		return 1
	}

	activeVer := getActiveShellVersionFor(nvxHome, provider.Name())
	if activeVer != "" && activeVer != resolvedVer {
		LogSuccess("%s swapped: %s ➔ %s (active in this shell)", display, activeVer, resolvedVer)
	} else {
		LogSuccess("Now using %s %s in this terminal.", display, resolvedVer)
	}
	return 0
}

func runDefault(query string, nvxHome string) {
	provider, version := parseRuntimeSpec(query)
	requireRuntimeVersion(query, version)
	resolvedVer, err := resolveLocalVersion(provider, version, nvxHome)
	if err != nil {
		LogError("Could not find installed version matching '%s': %v", version, err)
		os.Exit(1)
	}

	targetDir := filepath.Join(nvxHome, "versions", provider.Name(), resolvedVer)
	currentLink := runtimeCurrentLinkPath(nvxHome, provider.Name())

	err = CreateLink(currentLink, targetDir)
	if err != nil {
		LogError("Failed to set default version: %v", err)
		os.Exit(1)
	}

	// No PATH advice: the shim directory is the only one that belongs on PATH,
	// and a runtime directory ahead of it is what doctor reports as shadowing.
	LogSuccess("Global default %s version set to %s.", runtimeDisplayName(provider.Name()), resolvedVer)
	ensureShims(nvxHome)
}

func runList(nvxHome string) {
	printedAny := false
	for _, name := range orderedRuntimeNames() {
		provider := Providers[name]
		versions, err := provider.ListLocal(nvxHome)
		if err != nil || len(versions) == 0 {
			continue
		}
		printedAny = true

		activeVer := getActiveShellVersionFor(nvxHome, name)
		defaultVer := getGlobalDefaultVersionFor(nvxHome, name)

		fmt.Println(paintOut("36", "Installed "+runtimeDisplayName(name)+" versions:"))
		for _, v := range versions {
			prefix := "  "
			suffix := ""
			if v == activeVer {
				prefix = paintOut("32", "* ")
				suffix += " " + paintOut("32", "(active in this shell)")
			}
			if v == defaultVer {
				suffix += " " + paintOut("33", "(global default)")
			}
			fmt.Printf("%s%s%s\n", prefix, v, suffix)
		}
	}

	if !printedAny {
		LogWarn("No runtimes are installed. Run 'nvx install <version>' (Node.js) or 'nvx install bun' first.")
	}
}

// runListRemote prints remote Node.js releases, optionally narrowed to a query.
//
// The query used to be dropped on the floor: `ls-remote 22`, `ls-remote bun` and
// `ls-remote --all` all printed the identical latest-of-each-major table and
// exited 0. Swallowing an argument without complaint is bad enough on its own,
// but the default view is also latest-of-each-major, so there was no way at all
// to discover a specific patch release -- the v22.11.0 an .nvmrc might pin, say.
// And `ls-remote bun` answering with a table headed "Node.js versions" is simply
// the wrong answer to the question asked.
func runListRemote(query string) {
	query = strings.TrimSpace(query)
	// A runtime name is a question about that runtime, and this only knows about
	// Node. Say so rather than answering about a different one.
	if query != "" {
		if p, ok := Providers[strings.ToLower(query)]; ok && p.Name() != "node" {
			LogError("Remote listing is Node.js only; there is no release list for %s.", p.Name())
			os.Exit(1)
		}
		if strings.HasPrefix(query, "-") {
			LogError("Unknown option %q. Usage: nvx list-remote [version]", query)
			os.Exit(1)
		}
	}

	LogInfo("Fetching remote release list from %s...", nodeDistBase())
	releases, err := FetchReleases()
	if err != nil {
		LogError("Error fetching releases: %v", err)
		os.Exit(1)
	}

	// With a query, list every release that matches it rather than one per major:
	// narrowing to "22" is how someone looks for a specific 22.x, and collapsing
	// the answer back to one line per major would defeat the point of asking.
	if query != "" {
		matched := releasesMatching(query, releases)
		if len(matched) == 0 {
			LogError("No Node.js release matches %q.", query)
			os.Exit(1)
		}
		printReleaseTable(fmt.Sprintf("Node.js releases matching %q:", query), matched)
		return
	}

	var majorSeen = make(map[string]bool)
	var filtered []Release

	for _, r := range releases {
		parts := strings.Split(strings.TrimPrefix(r.Version, "v"), ".")
		if len(parts) == 0 {
			continue
		}
		major := parts[0]
		if !majorSeen[major] {
			majorSeen[major] = true
			filtered = append(filtered, r)
		}
		if len(filtered) >= 12 {
			break
		}
	}

	printReleaseTable("Latest release of each major Node.js version:", filtered)
}

// releasesMatching narrows a release list to those a version query names, by
// whole version or by major/minor prefix.
func releasesMatching(query string, releases []Release) []Release {
	want := "v" + strings.TrimPrefix(strings.ToLower(strings.TrimSpace(query)), "v")
	var matched []Release
	for _, r := range releases {
		v := strings.ToLower(r.Version)
		if v == want || strings.HasPrefix(v, want+".") {
			matched = append(matched, r)
		}
	}
	return matched
}

func printReleaseTable(heading string, releases []Release) {
	fmt.Println("\n" + paintOut("36", heading))
	fmt.Printf("%-10s  %-12s  %-15s  %-8s\n", "Version", "Release Date", "LTS Status", "Npm version")
	fmt.Println(strings.Repeat("-", 55))

	for _, r := range releases {
		ltsStr := "No"
		if r.IsLTS() {
			ltsStr = fmt.Sprintf("Yes (%s)", r.LTSName())
		}
		fmt.Printf("%-10s  %-12s  %-15s  %-8s\n", r.Version, r.Date, ltsStr, r.Npm)
	}
	fmt.Println("\nRun 'nvx install <version>' to download any of these versions.")
}

func runEnv(shell string, nvxHome string) {
	if err := generateShims(nvxHome); err != nil {
		LogWarn("Failed to generate PATH shims: %v", err)
	}

	exePath, err := os.Executable()
	if err != nil {
		exePath = "nvx"
	}
	fmt.Print(envScript(shell, exePath, filepath.Join(nvxHome, "bin")))
}

// envScript builds the shell integration script printed by `nvx env`. It fronts
// the shim dir on PATH (so nvx intercepts commands in every new shell) and then
// defines the `nvx` function plus directory-change auto-switch hooks. exePath is
// the nvx binary; shimDir is ~/.nvx/bin.
func envScript(shell, exePath, shimDir string) string {
	exe := strings.ReplaceAll(exePath, "\\", "/")
	// Quoted for the shell that will read it, not for Go. %q left $ and
	// backticks for bash to expand inside its double quotes: measured, a path
	// holding "$HOME" ran a path that did not exist, and every `nvx use` and
	// every cd hook failed with it.
	qexe := quotePOSIXShell(exe)
	prepend := shimPathPrependSnippet(shell, shimDir)

	// cmd.exe cannot evaluate output, so there is no function and no hook to
	// define, and the one thing to print is the PATH line. It is run with
	//   FOR /f "tokens=*" %i IN ('nvx env --shell=cmd') DO %i
	// and the shims then follow each project's version file with no hook at all.
	if shell == "cmd" {
		return prepend
	}

	if shell == "fish" {
		// Mirrors the zsh branch: a wrapper that evaluates `use` and `auto`, and
		// a hook on every directory change that is also run once at load, so a
		// terminal opened inside a project switches before the first cd. fish
		// fires --on-variable PWD only on a change, as zsh's chpwd does.
		qfish := quoteFish(exe)
		return prepend + fmt.Sprintf(`set -gx NVX_SHELL_INTEGRATION 1

function nvx
    if contains -- "$argv[1]" use auto
        set -l __nvx_out (command %s $argv --shell=fish)
        set -l __nvx_status $status
        if test $__nvx_status -eq 0; and test -n "$__nvx_out"
            printf '%%s\n' $__nvx_out | source
        end
        return $__nvx_status
    else
        command %s $argv
    end
end

function __nvx_auto --on-variable PWD
    set -l __nvx_out (command %s auto --shell=fish)
    if test -n "$__nvx_out"
        printf '%%s\n' $__nvx_out | source
    end
end
__nvx_auto
`, qfish, qfish, qfish)
	}

	if shell == "bash" || shell == "zsh" {
		return prepend + fmt.Sprintf(`export NVX_SHELL_INTEGRATION=1
__nvx_shell_type() {
    if [ -n "${ZSH_VERSION-}" ]; then
        echo "zsh"
    else
        echo "bash"
    fi
}

nvx() {
    local cmd="${1-}"
    if [ "$cmd" = "use" ] || [ "$cmd" = "auto" ]; then
        local stdout
        stdout=$(%s "$@" --shell="$(__nvx_shell_type)") || return $?
        if [ -n "$stdout" ]; then
            eval "$stdout"
        fi
    else
        %s "$@"
    fi
}

nvx_prompt_hook() {
    local exit_code=$?
    if [ "$PWD" != "${__nvx_last_pwd-}" ]; then
        export __nvx_last_pwd="$PWD"
        local stdout
        stdout=$(%s auto --shell="$(__nvx_shell_type)")
        if [ -n "$stdout" ]; then
            eval "$stdout"
        fi
    fi
    return $exit_code
}

if [[ -n "${ZSH_VERSION-}" ]]; then
    # Optimize using native zsh chpwd hook instead of prompt command
    nvx_chpwd_hook() {
        local stdout
        stdout=$(%s auto --shell=zsh)
        if [ -n "$stdout" ]; then
            eval "$stdout"
        fi
    }
    autoload -U add-zsh-hook
    add-zsh-hook chpwd nvx_chpwd_hook
    # chpwd only fires on a directory change, so a terminal opened inside a
    # project would keep the default version until the first cd. bash switches
    # on its first prompt; run the hook once here to match.
    nvx_chpwd_hook
elif [[ -n "${BASH_VERSION-}" ]]; then
    if [[ ! "${PROMPT_COMMAND-}" =~ nvx_prompt_hook ]]; then
        PROMPT_COMMAND="nvx_prompt_hook; ${PROMPT_COMMAND-}"
    fi
fi
`, qexe, qexe, qexe, qexe)
	}

	// PowerShell default.
	//
	// Two things here are not decoration, and both were silent failures on the
	// platform this project exists for.
	//
	// __nvx_call forces UTF-8 for the duration of a call because PowerShell decodes
	// a native command's stdout with [Console]::OutputEncoding -- a legacy OEM
	// codepage by default -- while nvx writes UTF-8. Without it, `nvx use` in a
	// home containing a non-ASCII character emits a PATH that arrives corrupted and
	// is then eval'd. See powershellASCIIPath for the measurement; that covers the
	// bootstrap, this covers every call afterwards.
	//
	// The prompt wrap is guarded because it was not idempotent. It captured
	// $old_prompt and the wrapper resolved that name at CALL time, so loading the
	// script twice made the wrapper call itself: prompt destroyed, then
	// CallDepthOverflow. Reloading a profile after upgrading nvx is enough to do
	// it, and the prompt is what drives auto-switching, so the failure takes
	// .nvmrc switching with it. The bash branch above has always guarded this.
	return prepend + fmt.Sprintf(`$env:NVX_SHELL_INTEGRATION = '1'
$global:__nvx_last_pwd = ""
$global:__nvx_exe = %s

function __nvx_call {
    $prev = $null
    try { $prev = [Console]::OutputEncoding; [Console]::OutputEncoding = [Text.Encoding]::UTF8 } catch {}
    try { & $global:__nvx_exe @args }
    finally { if ($prev) { try { [Console]::OutputEncoding = $prev } catch {} } }
}

function nvx {
    $cmd = $args[0]
    if ($cmd -eq "use" -or $cmd -eq "auto") {
        $stdout = __nvx_call @args --shell=powershell
        if ($LASTEXITCODE -ne 0) {
            throw "nvx $cmd failed (exit $LASTEXITCODE)."
        }
        if ($stdout) {
            $stdout | Out-String | Invoke-Expression
        }
    } else {
        __nvx_call @args
    }
}

function nvx_prompt_hook {
    if ($global:__nvx_last_pwd -ne $pwd) {
        $global:__nvx_last_pwd = $pwd
        $stdout = __nvx_call auto --shell=powershell
        if ($stdout) {
            $stdout | Out-String | Invoke-Expression
        }
    }
}

if (-not $global:__nvx_prompt_wrapped) {
    $global:__nvx_prompt_wrapped = $true
    if (Test-Path Function:\prompt) {
        $global:__nvx_old_prompt = $function:prompt
        $function:prompt = {
            nvx_prompt_hook
            . $global:__nvx_old_prompt
        }
    } else {
        $function:prompt = {
            nvx_prompt_hook
            "PS $pwd> "
        }
    }
}
`, powershellASCIIPath(exe))
}

// runAuto switches the shell to whatever this directory declares, and returns
// the process exit code.
//
// It used to return nothing, so a run that could not do what the directory asked
// still exited 0. `nvx auto` in a project pinned to a version you do not have
// printed "Run 'nvx install node@22'" and reported success, which is the silent
// failure this project keeps finding in other people's tools.
//
// Two different nothings, and only one is a failure. A directory that declares
// no runtime, or already has the right one active, is the ordinary case and
// exits 0. A directory that asks for something nvx could not deliver is not.
//
// Non-zero ONLY when stdout is a terminal. The shell integration runs this on
// every cd and pipes the result into eval; making that fail would put a failing
// status into every prompt in every directory without a match, which is a far
// worse bug than the one being fixed. A person who typed it gets the exit code,
// the hook never does -- the same distinction shouldPrintShellEnv draws, through
// the same seam.
func runAuto(nvxHome string, shell string) int {
	cwd, err := os.Getwd()
	if err != nil {
		return 0
	}
	// Requested and not delivered. Counted rather than a bool so the message can
	// say how many, and so "no runtime declared" stays distinguishable from
	// "declared and unmet".
	unmet := 0

	// Detect and switch every runtime the directory declares (e.g. .nvmrc and
	// .bun-version), building one combined PATH so Node and Bun coexist.
	pathAcc := os.Getenv("PATH")
	npmPrefix := ""
	var sessionEnv [][2]string
	changed := false

	for _, name := range orderedRuntimeNames() {
		provider := Providers[name]
		query, sourceFile, derr := provider.DetectConfig(cwd)
		if derr != nil || query == "" {
			if derr == nil && name == "node" {
				noteDevEnginesInAuto(nvxHome)
			}
			continue
		}
		display := runtimeDisplayName(name)

		resolvedVer, rerr := resolveLocalVersion(provider, query, nvxHome)
		if isUnsupportedRange(rerr) {
			// Not a missing download -- an expression nvx cannot read. Offering to
			// install it produces advice that cannot work ("Run 'nvx install
			// node@18 - 24'"), so say what is wrong with the file instead.
			LogWarn("[nvx] %s in %s: %v", display, filepath.Base(sourceFile), rerr)
			unmet++
			continue
		}
		if rerr != nil {
			if agentModeFlag {
				LogWarn("[nvx] %s %s is not installed. Run nvx install explicitly before switching.", display, query)
				return exitRefused
			}
			promptMsg := fmt.Sprintf("Directory requires %s %s (from %s), but it is not installed. Install it now?", display, query, filepath.Base(sourceFile))
			if PromptYesNo(promptMsg) {
				if ierr := provider.Install(query, nvxHome); ierr != nil {
					LogError("[nvx] Failed to install %s: %v", display, ierr)
					unmet++
					continue
				}
				resolvedVer, rerr = resolveLocalVersion(provider, query, nvxHome)
				if rerr != nil {
					unmet++
					continue
				}
			} else {
				LogWarn("[nvx] Directory requires %s %s (from %s) but it is not installed. Run 'nvx install %s@%s'.", display, query, filepath.Base(sourceFile), name, query)
				unmet++
				continue
			}
		}

		resolvedVer = preferDefaultInRange(provider, query, resolvedVer, nvxHome)
		if getActiveShellVersionFor(nvxHome, name) == resolvedVer {
			continue
		}

		targetDir := filepath.Join(nvxHome, "versions", name, resolvedVer)
		prefix := ""
		if name == "node" {
			prefix = resolveNpmPrefixDir(nvxHome, targetDir)
			npmPrefix = prefix
		}
		pathAcc = CleanAndBuildPath(pathAcc, nvxHome, targetDir, prefix)
		for k, v := range provider.SessionEnv(targetDir) {
			sessionEnv = append(sessionEnv, [2]string{k, v})
		}
		changed = true
		LogInfo("[nvx] Found %s: switching to %s %s", filepath.Base(sourceFile), display, resolvedVer)
	}

	if !changed {
		return autoExitCode(unmet)
	}
	fmt.Print(shellEnvAssignment(shell, "PATH", FormatPathForShell(shell, pathAcc)))
	if npmPrefix != "" {
		fmt.Print(shellEnvAssignment(shell, "NPM_CONFIG_PREFIX", FormatPathForShell(shell, npmPrefix)))
	}
	for _, kv := range sessionEnv {
		fmt.Print(shellEnvAssignment(shell, kv[0], kv[1]))
	}
	return autoExitCode(unmet)
}

// autoExitCode reports failure only to a person, never to the cd hook.
func autoExitCode(unmet int) int {
	if unmet > 0 && stdoutIsTerminal() {
		return 1
	}
	return 0
}

// resolveNpmPrefixDir returns the npm global prefix for the session: the
// project-local .nvx/npm_global dir when isolated tools are enabled by policy,
// otherwise the per-version npm_global dir shared across projects.
func resolveNpmPrefixDir(nvxHome, targetVersionDir string) string {
	policy, err := LoadPolicy(nvxHome)
	if err != nil {
		policy = Policy{}
	}
	return npmPrefixDirFor(policy, targetVersionDir)
}

// npmPrefixDirFor is resolveNpmPrefixDir for a caller that has the policy.
//
// The version-level directory is created here. `nvx use` pointed
// NPM_CONFIG_PREFIX at it and nothing made it, so `npm ls -g` failed with ENOENT
// (exit 254 on Linux) until a first global install happened to create it.
func npmPrefixDirFor(policy Policy, targetVersionDir string) string {
	if policy.Environment.IsolatedTools && policy.ProjectDir != "" {
		prefixDir := filepath.Join(policy.ProjectDir, ".nvx", "npm_global")
		if mkErr := makeNpmPrefixDir(prefixDir); mkErr == nil {
			return prefixDir
		}
		LogWarn("Failed to create project tools directory %s; falling back to version-level npm prefix.", prefixDir)
	}
	prefixDir := filepath.Join(targetVersionDir, "npm_global")
	if mkErr := makeNpmPrefixDir(prefixDir); mkErr != nil {
		LogDetail("Could not create %s: %v", prefixDir, mkErr)
	}
	return prefixDir
}

// emitSessionEnv prints the shell statements that activate a Node version
// (and its npm prefix) for the current terminal session.
func emitSessionEnv(shell, nvxHome, targetDir string) {
	runtimeName := runtimeFromVersionDir(nvxHome, targetDir)
	npmPrefixDir := ""
	if runtimeName == "" || runtimeName == "node" {
		npmPrefixDir = resolveNpmPrefixDir(nvxHome, targetDir)
	}

	newPath := CleanAndBuildPath(os.Getenv("PATH"), nvxHome, targetDir, npmPrefixDir)
	fmt.Print(shellEnvAssignment(shell, "PATH", FormatPathForShell(shell, newPath)))

	if npmPrefixDir != "" {
		fmt.Print(shellEnvAssignment(shell, "NPM_CONFIG_PREFIX", FormatPathForShell(shell, npmPrefixDir)))
	}

	// Runtime-specific session variables (none for node/bun today; the hook lets
	// future runtimes like Go/Rust set GOROOT/RUSTUP_HOME without new plumbing).
	lookupName := runtimeName
	if lookupName == "" {
		lookupName = "node"
	}
	if provider, ok := Providers[lookupName]; ok {
		for key, value := range provider.SessionEnv(targetDir) {
			fmt.Print(shellEnvAssignment(shell, key, value))
		}
	}
}

// Requests that widen the sandbox are never asked about. See trust_boundary.go.

// stdinInteractive and consoleYesNo are stdinIsInteractive and
// promptConsoleYesNo, held in variables so a test can put someone at the
// console: a person, or an agent typing into a pseudo-terminal.
var (
	stdinInteractive = stdinIsInteractive
	consoleYesNo     = promptConsoleYesNo
)

// PromptYesNo prints a message to the console TTY and reads a Y/N keypress, bypassing standard redirections.
//
// It asks the questions that are not about security, such as whether to
// download a runtime that is missing. The pre-install checks go through
// askCheck, which records the answer.
func PromptYesNo(message string) bool {
	hint := genericDenialHint
	if agentModeFlag {
		LogWarn("--agent-mode is set, so nvx refuses instead of asking: %s", message)
		return false
	}
	if yesFlag || nvxYesSet() {
		return true
	}
	if os.Getenv("NVX_NONINTERACTIVE") == "true" || os.Getenv("NVX_NONINTERACTIVE") == "1" {
		LogWarn("Non-interactive environment: denying prompt. %s Prompt was: %s", hint, message)
		return false
	}

	// A console existing is not the same as a human being present.
	//
	// This used to go straight to CONIN$/dev/tty, deliberately bypassing
	// redirections so a prompt still worked when stdout was piped. But that also
	// meant a caller with stdin redirected -- a CI step, an agent harness, a
	// script piping input -- got a prompt read from a console nobody was watching,
	// and simply stopped. README and SECURITY.md both promise the operation is
	// denied in that case; instead it neither approved nor denied, and an install
	// sat at "Verifying package" until it was killed.
	//
	// Gate on stdin specifically. A redirected stdin means nobody is there to
	// answer, whatever the console says. Redirected stdout is still fine: stdin
	// stays a character device, so an interactive user piping output is unaffected
	// -- which is the case the CONIN$ path was written for in the first place.
	if !stdinInteractive() {
		LogWarn("Non-interactive environment: denying prompt. %s Prompt was: %s", hint, message)
		return false
	}

	return consoleYesNo(message, hint)
}

// genericDenialHint is the advice for a question that has no narrower answer:
// the blanket switches are the only way through it. NVX_YES comes first because
// it works through the shims, and -y only before the command.
const genericDenialHint = "Set NVX_YES=true, or put -y before the command (nvx -y ...), to approve automatically."

// promptConsoleYesNo does the console interaction itself, shared by PromptYesNo
// and askCheck so the two cannot drift in how they read an answer.
func promptConsoleYesNo(message, hint string) bool {
	var ttyIn, ttyOut *os.File
	var err error

	// Fail closed when no interactive TTY is available. Auto-approving in CI
	// would silently bypass security prompts (vulnerability warnings, install
	// script confirmations) in exactly the environments where supply-chain
	// attacks land. Non-interactive users must opt in via -y or NVX_YES=true.
	if runtime.GOOS == "windows" {
		ttyOut, err = os.OpenFile("CONOUT$", os.O_WRONLY, 0)
		if err != nil {
			LogWarn("Non-interactive environment: denying prompt. %s Prompt was: %s", hint, message)
			return false
		}
		defer ttyOut.Close()

		ttyIn, err = os.OpenFile("CONIN$", os.O_RDONLY, 0)
		if err != nil {
			LogWarn("Non-interactive environment: denying prompt. %s Prompt was: %s", hint, message)
			return false
		}
		defer ttyIn.Close()
	} else {
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			LogWarn("Non-interactive environment: denying prompt. %s Prompt was: %s", hint, message)
			return false
		}
		defer tty.Close()
		ttyIn = tty
		ttyOut = tty
	}

	// [y/N], and a bare Enter denies.
	//
	// This read `[Y/n]` and treated \r and \n as approval, so the default answer
	// to every question nvx asks was yes -- including "this project policy loosens
	// nvx security settings, trust it?", "allow outbound connection to X?",
	// trusted-tool approval, and "proceed with installation despite active
	// vulnerabilities?". Every caller of both prompt functions is a question about
	// whether to permit something; none of them is a routine confirmation.
	//
	// That made a stray newline in the console buffer an approval, which is a
	// strange way to lose a security decision, and it was the one place on this
	// path that did not fail closed: non-interactive denies, -y/--agent-mode/
	// NVX_YES deliberately do not approve, only NVX_TRUST_YES does. An acceptance
	// pass found it by reading the two lines rather than by being bitten.
	//
	// Approval is now an explicit y. Anything else -- Enter, n, a stray byte, a
	// short read -- denies, so the failure modes all land on the safe side.
	fmt.Fprintf(ttyOut, "\x1b[33m?\x1b[0m %s [y/N]: ", message)

	var buf [10]byte
	n, err := ttyIn.Read(buf[:])
	return promptAnswerApproves(buf[:], n, err)
}

// promptAnswerApproves decides whether what the console returned is a yes.
//
// Split out from the read so it can be tested: promptConsoleYesNo opens CONIN$ or
// /dev/tty, which a test cannot supply, so the decision that actually matters had
// no coverage while the enclosing function had plenty. That is how it went
// unnoticed that Enter meant yes.
func promptAnswerApproves(buf []byte, n int, err error) bool {
	if err != nil || n == 0 || len(buf) == 0 {
		return false
	}
	return strings.ToLower(string(buf[0])) == "y"
}

// parsePackageQuery splits a package install query (e.g. lodash@4.17.21 or @types/node@18.0.0)
//
// An npm alias, alias@npm:target@range, installs target, so target and its
// range are what it returns. Checked under the alias name, `myalias@npm:left-pad`
// passed a blocklist that stopped `left-pad` itself.
func parsePackageQuery(query string) (string, string) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", ""
	}

	// The name ends at the first "@" after a scope's leading one.
	name, version := query, ""
	if i := strings.Index(query[1:], "@"); i >= 0 {
		name, version = query[:i+1], query[i+2:]
	}
	if strings.HasPrefix(strings.ToLower(version), "npm:") {
		return parsePackageQuery(version[len("npm:"):])
	}
	return name, version
}

type packageQueryKey struct{ name, query string }

type packageDetails struct {
	version     string
	publishTime time.Time
	hasScripts  bool
	err         error
	// The registry's tarball record, fetched for a lockfile entry only.
	dist    npmDist
	distErr error
}

// verifyFetchConcurrency bounds the registry requests prefetchPackageDetails
// has in flight at once.
const verifyFetchConcurrency = 8

// prefetchPackageDetails fetches registry metadata for every registry package
// in args, a bounded number at a time, before runVerifyInstall walks them.
//
// The walk fetched each package as it reached it, one request at a time. For
// an explicit `npm install foo` that is one request, but `npm ci` verifies
// every lockfile entry: measured on a 651-entry lockfile, 74 s and then 36 s,
// against 1 s for npm's own dry run. The walk itself stays sequential,
// because its prompts must come one at a time and in order; only the network
// wait moves ahead of it.
func prefetchPackageDetails(args []string) map[packageQueryKey]packageDetails {
	return prefetchVerifyDetails(specTargets(args))
}

func prefetchVerifyDetails(targets []verifyTarget) map[packageQueryKey]packageDetails {
	type job struct {
		key  packageQueryKey
		dist bool
	}
	var jobs []job
	index := map[packageQueryKey]int{}
	for _, t := range targets {
		if targetSourceKind(t) != "" {
			continue
		}
		name, query := parsePackageQuery(t.spec)
		k := packageQueryKey{name, query}
		if name == "" {
			continue
		}
		if i, ok := index[k]; ok {
			jobs[i].dist = jobs[i].dist || t.carriesSource()
			continue
		}
		index[k] = len(jobs)
		jobs = append(jobs, job{k, t.carriesSource()})
	}

	out := make(map[packageQueryKey]packageDetails, len(jobs))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, verifyFetchConcurrency)
	for _, j := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func(j job) {
			defer wg.Done()
			defer func() { <-sem }()
			k := j.key
			v, pub, scripts, err := resolveNpmPackageDetailsForVerify(k.name, k.query)
			d := packageDetails{version: v, publishTime: pub, hasScripts: scripts, err: err}
			if j.dist && err == nil {
				// A lockfile entry's query is its exact version.
				d.dist, d.distErr = fetchNpmDistForVerify(k.name, k.query)
			}
			mu.Lock()
			out[k] = d
			mu.Unlock()
		}(j)
	}
	wg.Wait()
	return out
}

const blockedReason = "the security policy blocks one of its packages"

// refuseBlocked refuses, and records, a package on blocked_packages.
func refuseBlocked(policy Policy, nvxHome, name string) bool {
	if !policy.IsBlocked(name) {
		return false
	}
	LogError("Blocked by security policy: Package %q is blacklisted.", name)
	recordCheckRefused(nvxHome, checkInfo{check: checkBlockedPackage, pkg: name})
	explainCheckRefusal(checkRemedy{})
	return true
}

// targetPackageName is the package a target installs, or "" for a spec that
// does not say, such as a bare path.
func targetPackageName(t verifyTarget) string {
	if t.name != "" {
		return t.name
	}
	if targetSourceKind(t) != "" {
		return declaredPackageName(t.spec)
	}
	name, _ := parsePackageQuery(t.spec)
	return name
}

// targetSourceKind names where a target comes from when that is not the
// registry, or returns "".
func targetSourceKind(t verifyTarget) string {
	if t.sourceKind != "" {
		return t.sourceKind
	}
	return nonRegistrySpecKind(t.spec)
}

// runVerifyInstall verifies packages against policy blocklists, typosquatting, and the real-time OSV CVE database.
// runVerifyInstall runs the pre-install security checks and returns the exit
// code the caller should use: 0 to proceed, 1 to abort.
//
// It used to call os.Exit itself. That skipped runShim's run trace on every
// abort path, so the runs that never got recorded were exactly the ones worth
// recording -- policy blocks, typosquat aborts, CVE aborts, script refusals --
// and `nvx audit --failures` could not see a single one of them. Returning the
// code means the caller's bookkeeping runs.
// The second return value is a short, fixed description of why a run was
// refused, or "" when it was not. It is developer-authored text and never
// contains a package specifier: one can be a URL with credentials in it (see the
// note on LogWarn), and this reason is shown to an MCP client and may be logged
// there. See mcp_refusal.go.
func runVerifyInstall(args []string, nvxHome string) (int, string) {
	return runVerifyTargets(specTargets(args), nvxHome)
}

// runVerifyTargets is runVerifyInstall over targets, which can carry what a
// lockfile says about each package. It reads the registries an npm run outside
// the sandbox would use.
func runVerifyTargets(targets []verifyTarget, nvxHome string) (int, string) {
	return runVerifyTargetsWith(targets, nvxHome, loadNpmRegistryConfig(projectManifestDir(), false), "")
}

// runVerifyTargetsWith runs the checks with each package looked up on the
// registry regs names for it. scriptsOff says where the command turns
// lifecycle scripts off (see ignoreScriptsSource), or is "" when they run.
func runVerifyTargetsWith(targets []verifyTarget, nvxHome string, regs npmRegistryConfig, scriptsOff string) (int, string) {
	policy, err := LoadPolicy(nvxHome)
	if err != nil {
		LogError("Failed to load security policy: %v", err)
		return 1, "its security policy could not be read"
	}

	setCheckRegistries(regs)
	popularList := LoadPopularPackages(nvxHome)
	var osvQueries []OSVQuery
	scriptsSkipRecorded := false
	reportPublicOnlyChecksSkipped(nvxHome, targets, regs)
	details := prefetchVerifyDetails(targets)
	lookupDownloads := memoizeDownloads(weeklyDownloads)

	for _, t := range targets {
		arg := t.spec
		// Classified before the name/version split, which would mangle a git URL
		// carrying a user@host.
		if kind := targetSourceKind(t); kind != "" {
			// The blocklist names packages, and most of these specs name one:
			// left-pad@github:user/repo installs as left-pad. Until 2026-10-01 none
			// of them was compared with it.
			name := targetPackageName(t)
			if name == "" {
				LogWarn("%s is %s rather than a registry package name; the blocklist, typosquat, advisory and release-age checks do not apply to it.", arg, kind)
				continue
			}
			if refuseBlocked(policy, nvxHome, name) {
				return 1, blockedReason
			}
			LogWarn("%s comes from %s rather than the registry. It is not on blocked_packages as %s, and the typosquat, advisory and release-age checks do not apply to it.", arg, kind, name)
			continue
		}
		pkgName, versionQuery := parsePackageQuery(arg)
		if pkgName == "" {
			continue
		}

		// 1. Policy Blocklist Check
		if refuseBlocked(policy, nvxHome, pkgName) {
			return 1, blockedReason
		}

		// The download counts and OSV describe the public registry, and both
		// are asked by package name. A package from another registry is not the
		// one they describe, and its name is not sent to them.
		public := isPublicNpmRegistry(regs.registryFor(pkgName))

		// 2. Typosquatting Check. A typosquat is a name someone typed wrongly, so
		// it applies to what the user chose and not to the dependencies a package
		// brought in. Asking api.npmjs.org about every package in a 415-package
		// tree got HTTP 429 on 2026-10-04, and the fallback refused `regex`.
		if public && !t.transitive && policy.Typosquatting.Enabled && !policy.IsTrustedPackage(pkgName) {
			maxDist := policy.Typosquatting.MaxDistance
			if maxDist <= 0 {
				maxDist = 2
			}
			if verdict := assessTyposquatWith(pkgName, popularList, maxDist, lookupDownloads); verdict.suspect != "" {
				suspect := verdict.suspect
				pkgDownloads, suspectDownloads := verdict.pkgDownloads, verdict.suspectDownloads
				info := checkInfo{check: checkTyposquat, pkg: pkgName, detail: "close to " + suspect,
					what:    fmt.Sprintf("%s looks like a typosquat of %s", pkgName, suspect),
					aborted: "Installation aborted: the typosquatting warning was not approved."}

				var msg string
				if verdict.lookupErr != nil {
					// Said in the question as well as the log: the answer depends on it.
					// A 429, a proxy block or no network at all lands here, and the
					// prompt used to read as a measured finding.
					info.detail += ", weekly-download lookup failed"
					msg = fmt.Sprintf("Package %q is close to popular package %q (edit distance <= %d), but the weekly-download lookup on api.npmjs.org failed (%v), "+
						"so this is a name-similarity guess and not a measured typosquat. Proceed anyway?",
						pkgName, suspect, maxDist, verdict.lookupErr)
				} else if suspectDownloads > 0 {
					msg = fmt.Sprintf("Package %q is suspiciously close to popular package %q (edit distance <= %d).\n"+
						"    - %s: %d weekly downloads\n"+
						"    - %s: %d weekly downloads\n"+
						"  This is a high-probability typosquatting threat. Proceed anyway?",
						pkgName, suspect, maxDist, pkgName, pkgDownloads, suspect, suspectDownloads)
				} else {
					msg = fmt.Sprintf("Package %q is suspiciously close to popular package %q (edit distance <= %d). Typo threat? Proceed anyway?",
						pkgName, suspect, maxDist)
				}

				if !askCheck(nvxHome, info, msg, typosquatRemedy(pkgName)) {
					return 1, "a package looked like a typosquat and the warning was not approved"
				}
			}
		}

		LogDetail("Verifying package %q...", pkgName)
		d := details[packageQueryKey{pkgName, versionQuery}]
		resolvedVer, pubTime, hasScripts, err := d.version, d.publishTime, d.hasScripts, d.err
		if err == nil && t.carriesSource() {
			err = d.distErr
		}
		if err != nil {
			// The prompt names the vulnerability scan as well, because skipping it
			// is what approving here actually does.
			//
			// Three checks hang off this metadata: install scripts, release age, and
			// -- through the resolved version appended at the bottom of this loop --
			// the OSV advisory scan. The `continue` below skips all three, and the
			// question asked about "metadata checks", which reads as the registry
			// lookup that just failed rather than as the CVE check further down. So
			// someone approving a transient registry error also silently gave up the
			// advisory scan for that package, and the run reported no vulnerabilities
			// because it never asked.
			//
			// nvx cannot run the scan anyway: OSV is queried by exact version, and
			// the version is what could not be resolved. What was missing is saying
			// so.
			msg := fmt.Sprintf("Could not verify registry metadata for %s: %v. "+
				"Proceed without metadata checks AND without the vulnerability scan for it?", pkgName, err)
			if !askCheck(nvxHome, checkInfo{check: checkRegistryLookup, pkg: pkgName,
				what:    pkgName + " installs without its registry metadata checks or a vulnerability scan",
				aborted: "Installation aborted because registry metadata could not be verified."},
				msg, unreachableRemedy("registry")) {
				return 1, "the registry metadata for a package could not be verified"
			}
			// One literal, not two joined with "+": TestEveryLogWarnUsesALiteralFormat
			// requires the format to be a single literal, because that is what makes
			// "a rendered warning cannot carry runtime data into audit.log" checkable
			// by parsing rather than by reading.
			LogWarn("Proceeding without registry metadata checks for %s, and without scanning it for known vulnerabilities: advisories are looked up by exact version, and its version could not be resolved.", pkgName)
			continue
		}

		// A lockfile entry is installed from its own URL and hash, so they must
		// be the registry's for the name and version checked here.
		if t.carriesSource() {
			if problem := lockEntryMismatch(t, d.dist); problem != "" {
				LogError("The lockfile entry for %s@%s does not match the registry: %s.", pkgName, resolvedVer, problem)
				recordCheckRefused(nvxHome, checkInfo{check: checkLockfileSource, pkg: pkgName, version: resolvedVer, detail: problem})
				explainCheckRefusal(checkRemedy{text: "The package manager would install what the entry points at, which may be another package. If the lockfile is your own, delete this entry and run the install again to write it from the registry."})
				return 1, "a lockfile entry does not match the registry's record of that package"
			}
		}
		hasScripts = hasScripts || t.hasInstallScript

		// 3. Installation Script Execution Check
		if hasScripts && scriptsOff != "" {
			// The package manager runs none of these scripts, so there is nothing
			// to ask about or refuse, and enforce_ignore_scripts is met by the
			// request itself. Recorded once, and silent otherwise.
			if !scriptsSkipRecorded {
				scriptsSkipRecorded = true
				recordScriptCheckSkipped(nvxHome, scriptsOff)
			}
		} else if hasScripts && policy.InstallScriptsTrusted(pkgName) {
			// Said out loud every time, and as a warning rather than a detail. The
			// exemption skips the one prompt standing between a compromised
			// postinstall and this machine, so the run that used it says so whether
			// or not anyone asked for detail.
			LogWarn("Running %s@%s install scripts unasked: it is named in install_scripts.trusted_packages.", pkgName, resolvedVer)
			auditLog(nvxHome, "install_scripts_exempt", map[string]string{"package": pkgName, "version": resolvedVer})
		} else if hasScripts {
			LogWarn("Package %s@%s contains installation scripts (preinstall/postinstall/install).", pkgName, resolvedVer)
			LogWarn("Malicious packages often execute rogue code during the install phase.")
			if policy.EnforceIgnoreScripts {
				LogError("Blocked by security policy: %s has install scripts, and enforce_ignore_scripts is on.", pkgName)
				recordCheckRefused(nvxHome, checkInfo{check: checkEnforceNoScripts, pkg: pkgName, version: resolvedVer})
				line := policyEntryLine("install_scripts", "trusted_packages", []string{pkgName})
				explainCheckRefusal(checkRemedy{
					text: "To install without running its scripts, pass --ignore-scripts. To let this package's install scripts run, add it to install_scripts.trusted_packages in ~/.nvx/policy.json: " +
						line + ". To drop the rule for every package, set enforce_ignore_scripts to false.",
					line: line,
				})
				return 1, "the security policy disallows package install scripts"
			} else {
				// Not "on your host": these run contained, and saying otherwise
				// overstates the risk of approving while understating what the
				// sandbox is doing for you.
				msg := fmt.Sprintf("Package %s@%s contains install scripts. Run them (contained)?", pkgName, resolvedVer)
				if !askCheck(nvxHome, checkInfo{check: checkInstallScripts, pkg: pkgName, version: resolvedVer,
					what:    fmt.Sprintf("%s@%s runs its install scripts", pkgName, resolvedVer),
					aborted: "Installation aborted: the install-script warning was not approved."},
					msg, installScriptsRemedy(pkgName)) {
					return 1, "a package runs install scripts and the warning was not approved"
				}
			}
		}

		// 4. Release Age Check (supply chain cooling-off window)
		// Only the release-age list waives the release-age check now. Until
		// 2026-09-08 typosquatting.trusted_packages did as well, so a file written
		// against that would quietly start prompting again -- and in the case this
		// feature exists for, a non-interactive MCP launch, a prompt is a denial. So
		// that file gets told what to change instead of discovering it.
		//
		// A version the registry gives no publish time for passed this check
		// until 2026-10-07, so a registry that leaves `time` out let every
		// version through the window unasked. An age nvx cannot establish is
		// now asked about as one inside the window is, the way an advisory with
		// no rating counts above every floor.
		if policy.ReleaseAgeEnabled() && !policy.IsReleaseAgeTrusted(pkgName) && pubTime.IsZero() {
			windowHours := policy.ReleaseAgeMinHours()
			msg := fmt.Sprintf("The registry gives no publish time for %s@%s, so nvx cannot tell whether it was published inside the %d-hour release-age window. Proceed?",
				pkgName, resolvedVer, windowHours)
			if !askCheck(nvxHome, checkInfo{check: checkReleaseAge, pkg: pkgName, version: resolvedVer,
				detail:  "publish time unknown",
				what:    fmt.Sprintf("%s@%s has no publish time, so its release age is unknown", pkgName, resolvedVer),
				aborted: "Installation aborted: the release age of a package version is unknown and proceeding was not approved."},
				msg, releaseAgeUnknownRemedy(pkgName)) {
				return 1, "the release age of a package version could not be established"
			}
		} else if policy.ReleaseAgeEnabled() && !policy.IsReleaseAgeTrusted(pkgName) && publishAgeShouldWarn(pubTime, policy.ReleaseAgeMinHours(), time.Now()) {
			age := time.Since(pubTime)
			windowHours := policy.ReleaseAgeMinHours()
			msg := fmt.Sprintf("Package %s@%s was published only %.1f hours ago (on %s). Supply chain compromises are often caught within %d hours. Proceed?",
				pkgName, resolvedVer, age.Hours(), pubTime.Format("2006-01-02 15:04:05"), windowHours)
			if policy.IsTrustedPackage(pkgName) {
				LogWarn("%s is in typosquatting.trusted_packages, which no longer waives this check.", pkgName)
				LogInfo("Add it to release_age.trusted_packages to skip the cooling-off window for it.")
			}
			if !askCheck(nvxHome, checkInfo{check: checkReleaseAge, pkg: pkgName, version: resolvedVer,
				detail:  fmt.Sprintf("published %.1f hours ago", age.Hours()),
				what:    fmt.Sprintf("%s@%s was published %.1f hours ago, inside the %d-hour release-age window", pkgName, resolvedVer, age.Hours(), windowHours),
				aborted: "Installation aborted: the release-age warning was not approved."},
				msg, releaseAgeRemedy(pkgName)) {
				return 1, "a package version was published inside the release-age cooling-off window"
			}
		}

		if public {
			osvQueries = append(osvQueries, OSVQuery{
				Package: OSVPackage{Name: pkgName, Ecosystem: "npm"},
				Version: resolvedVer,
			})
		}
	}

	// 5. Batch Vulnerability Scan (CVEs / OSV database)
	if len(osvQueries) > 0 {
		LogDetail("Scanning OSV database for known vulnerabilities...")
		vulns, err := scanVulnerabilitiesBatchForVerify(osvQueries)
		if err != nil {
			msg := fmt.Sprintf("Vulnerability database scan failed: %v. Proceed without CVE checks?", err)
			if !askCheck(nvxHome, checkInfo{check: checkOSVLookup,
				what:    "the install goes ahead without the vulnerability database scan",
				aborted: "Installation aborted because vulnerability checks could not be completed."},
				msg, unreachableRemedy("vulnerability database")) {
				return 1, "its vulnerability checks could not be completed"
			}
			LogWarn("Proceeding without vulnerability database results.")
		} else if remaining, accepted := splitAllowedAdvisories(policy, vulns); len(remaining) > 0 {
			reportAcceptedAdvisories(nvxHome, policy, accepted)
			LogError("Vulnerability Scan Alert: Found active vulnerabilities!")
			for pkgKey, list := range remaining {
				fmt.Fprintf(os.Stderr, "  %s %s:\n", paint("31", "●"), pkgKey)
				for _, v := range list {
					fmt.Fprintf(os.Stderr, "    - %s: %s\n", v.ID, v.Summary)
				}
			}
			fmt.Fprintln(os.Stderr)
			// A package known to be malicious is refused, never asked about.
			// -y, --agent-mode and NVX_YES approved it until 2026-10-07. Measured
			// that day, NVX_AGENT_MODE=1 installed discord.dll despite
			// MAL-2025-18479. Only an allowed_advisories entry naming the
			// advisory lets one through (see BlocksInstall).
			if malicious, pkgs := maliciousAdvisories(remaining); len(malicious) > 0 {
				LogError("Blocked: OSV lists %s as malicious (%s).", strings.Join(pkgs, ", "), strings.Join(malicious, ", "))
				recordCheckRefused(nvxHome, checkInfo{check: checkMaliciousPackage, pkg: strings.Join(pkgs, ","), detail: strings.Join(malicious, ",")})
				explainCheckRefusal(maliciousRemedy(malicious))
				return 1, "a package is known to be malicious"
			}
			ids := advisoryIDs(remaining)
			if !askCheck(nvxHome, checkInfo{check: checkVulnerability, detail: strings.Join(ids, ","),
				what:    "the install goes ahead despite " + strings.Join(ids, ", "),
				aborted: "Installation aborted: the vulnerability warning was not approved."},
				"Proceed with installation despite active vulnerabilities?", advisoryRemedy(ids)) {
				return 1, "a package has a known active vulnerability and the warning was not approved"
			}
		} else if len(accepted) > 0 {
			// Every advisory found was one the policy accepts. Reported, and never
			// as "clean": a scan that found something and was told to allow it is a
			// different state from one that found nothing, and printing the latter
			// would be nvx misreporting its own result.
			reportAcceptedAdvisories(nvxHome, policy, accepted)
		} else {
			LogDetail("Vulnerability scan clean. No active CVEs found.")
		}
	}
	return 0, ""
}
