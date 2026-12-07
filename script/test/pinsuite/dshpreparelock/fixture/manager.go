package fixture

import "strings"

// fakeManagerTemplate is the fixture-confined package manager: the one fake this suite carries.
// Its four record destinations are placeholders a program is written with (recordPaths.program),
// never environment variables, because a destination a row can set is a destination a row can
// point somewhere the validator does not read.
//
// It is the shell suite's own fake, kept verbatim, because every case's expectation about
// what a resolution is is expressed in what this program does. It records the argv, the
// environment and the staged lock's dsh selection, and it simulates `--version`, the
// lockfile-only resolution and the frozen install separately, so a case can make any one
// of them fail or leave a bad payload behind.
//
// It stays a shell program rather than a Go fixture program because the manager is a
// child of `run-pnpm.sh`, and the property under test is what the driver and the envelope
// do with a manager's argv, streams and exit status. A Go fake would have to answer the
// same questions with more machinery and would prove nothing extra.
//
// It also *reads* its own argv, once, the way a manager does: options stop at `--`,
// `--opt VALUE` and `--opt=VALUE` are one option, and the last occurrence wins. It records
// the store it would therefore use, so the suite never re-derives that from a joined command
// line -- a second reader of the same grammar is how a row came to accept a later
// `--store-dir /outside/store` (review, round 3).
const fakeManagerTemplate = `#!/usr/bin/env bash
set -u
# The four record destinations were baked in when this program was written. Nothing in the
# environment names them, so no case can redirect a record; an empty one aborts rather than
# discarding the record, because a run that reports no manager calls over a record nobody wrote is
# the failure this program exists to make impossible.
record_argv=@@ARGV@@
record_env=@@ENV@@
record_stage=@@STAGE@@
record_pid=@@PID@@
for record in "$record_argv" "$record_env" "$record_stage" "$record_pid"; do
    if [ -z "$record" ]; then
        echo 'stub pnpm: a record destination was not baked in' >&2
        exit 12
    fi
done
printf '%s\n' "$*" >>"$record_argv"
store=''
store_pending=0
options_open=1
for arg in "$@"; do
    if [ "$options_open" = 0 ]; then
        continue
    fi
    if [ "$store_pending" = 1 ]; then
        store=$arg
        store_pending=0
        continue
    fi
    case $arg in
        --) options_open=0 ;;
        --store-dir) store_pending=1 ;;
        --store-dir=*) store=${arg#--store-dir=} ;;
    esac
done
missing_store_value=0
if [ "$store_pending" = 1 ]; then
    store='<missing --store-dir value>'
    missing_store_value=1
fi
# An independent identity for this invocation's scratch: the children the invocation made
# under the fixture root the suite owns. The store and HOME the driver names are outputs of
# the code under test, so neither can be the answer to "which scratch is this".
root=${AGENT_VM_FIXTURE_ROOT:-${AGENT_VM_SCRATCH_ROOT:-}}
scratches=''
scratch_reals=''
if [ -n "$root" ]; then
    for candidate in "$root"/dsh-*; do
        # Any entry counts, a link included: an enumeration that skips a shape the
        # assertion then trusts is how a decoy stayed invisible to one half and
        # authoritative to the other.
        [ -e "$candidate" ] || [ -L "$candidate" ] || continue
        scratches="$scratches ${candidate}"
        if [ -L "$candidate" ]; then
            scratch_reals="$scratch_reals <symlink>"
        else
            scratch_reals="$scratch_reals $(cd "$candidate" && pwd -P)"
        fi
    done
fi
home_link=no
[ -L "${HOME-}" ] && home_link=yes
home_real=''
[ -n "${HOME-}" ] && [ -d "${HOME}" ] && home_real=$(cd "$HOME" && pwd -P)
store_link=no
[ -n "$store" ] && [ -L "$store" ] && store_link=yes
# The store's shape, because a private store is a directory pnpm creates: a path that is
# something else already holds bytes this invocation did not put there.
store_kind=absent
if [ -n "$store" ]; then
    if [ -d "$store" ]; then
        store_kind=directory
    elif [ -f "$store" ]; then
        store_kind=file
    elif [ -e "$store" ]; then
        store_kind=other
    fi
fi
store_parent_real=''
store_parent=$(dirname "$store")
[ -n "$store" ] && [ -d "$store_parent" ] && store_parent_real=$(cd "$store_parent" && pwd -P)
# The six private-state variables, each recorded as given, resolved, and with whether the
# path itself is a link: a symlinked cache keeps its spelling and changes where the bytes go.
state_links=''
state_reals=''
for key in HOME XDG_CONFIG_HOME XDG_CACHE_HOME XDG_DATA_HOME XDG_STATE_HOME TMPDIR; do
    eval "value=\${$key-}"
    state_links="$state_links $key=$([ -n "$value" ] && [ -L "$value" ] && echo yes || echo no)"
    real=''
    [ -n "$value" ] && [ -d "$value" ] && real=$(cd "$value" && pwd -P)
    state_reals="$state_reals $key=$real"
done
# The call index is this invocation's position in its own argv log, and every block is
# terminated: a call whose environment was never recorded must be visible as a gap.
call=$(wc -l <"$record_argv" 2>/dev/null | tr -d ' ')
call=${call:-0}
# The block is written before any work, so a call that is killed mid-flight still has a
# complete, terminated record. What the install branch learns later is written in a fact block
# that names this call, and the suite accepts it only inside this call's window.
{
    printf 'call=%s\n' "$call"
    printf 'cwd=%s\n' "$PWD"
        printf 'effective-store=%s\n' "$store"
    printf 'scratches=%s\n' "${scratches# }"
    printf 'scratch-reals=%s\n' "${scratch_reals# }"
    printf 'home-link=%s\n' "$home_link"
    printf 'home-real=%s\n' "$home_real"
    printf 'store-link=%s\n' "$store_link"
    printf 'store-kind=%s\n' "$store_kind"
    printf 'store-parent-real=%s\n' "$store_parent_real"
    printf 'state-links=%s\n' "${state_links# }"
    printf 'state-reals=%s\n' "${state_reals# }"
    printf 'HOME=%s\n' "${HOME-}"
    printf 'XDG_CONFIG_HOME=%s\n' "${XDG_CONFIG_HOME-}"
    printf 'XDG_CACHE_HOME=%s\n' "${XDG_CACHE_HOME-}"
    printf 'XDG_DATA_HOME=%s\n' "${XDG_DATA_HOME-}"
    printf 'XDG_STATE_HOME=%s\n' "${XDG_STATE_HOME-}"
    printf 'TMPDIR=%s\n' "${TMPDIR-}"
    for key in PNPM_CONFIG_MINIMUM_RELEASE_AGE PNPM_CONFIG_MINIMUM_RELEASE_AGE_STRICT \
        PNPM_CONFIG_MINIMUM_RELEASE_AGE_IGNORE_MISSING_TIME PNPM_CONFIG_TRUST_POLICY \
        PNPM_CONFIG_IGNORE_SCRIPTS; do
        printf '%s=%s\n' "$key" "${!key-}"
    done
    printf 'call-end=%s\n' "$call"
} >>"$record_env"
# A manager refuses an option with no value rather than keeping the previous one.
if [ "$missing_store_value" = 1 ]; then
    echo 'stub pnpm: missing value for --store-dir' >&2
    exit 2
fi
verb=other
for arg in "$@"; do
    case $arg in
        --version) verb=version ;;
        --lockfile-only) verb=lock ;;
        --prod) verb=install ;;
    esac
done
case $verb in
    version)
        if [ "${STUB_FAIL_VERSION:-0}" = 1 ]; then
            echo 'stub pnpm: version failed' >&2
            exit 7
        fi
        printf '%s\n' "${STUB_VERSION:-11.11.0}"
        ;;
    lock)
        if [ -n "${STUB_SLEEP_LOCK:-}" ]; then
            printf '%s' "$$" >"$record_pid"
            printf 'stub pnpm: resolving\n' >&2
            sleep "$STUB_SLEEP_LOCK"
        fi
        if [ "${STUB_FAIL_LOCK:-0}" = 1 ]; then
            echo 'stub pnpm: resolution failed' >&2
            exit 7
        fi
        if [ -f pnpm-lock.yaml ]; then
            printf 'seed=%s\n' "$(jq -r '.importers["."].dependencies["@deepseek-ai/dsh"].version // empty' pnpm-lock.yaml)" >>"$record_stage"
        else
            printf 'seed=none\n' >>"$record_stage"
        fi
        [ -n "${STUB_RESULT:-}" ] || { echo 'stub pnpm: STUB_RESULT unset' >&2; exit 4; }
        cp "$STUB_RESULT/package.json" "$STUB_RESULT/pnpm-lock.yaml" .
        if [ "${STUB_MUTATE_PREFIX:-0}" = 1 ]; then
            ln -s "$STUB_OUTSIDE" "$STUB_PREFIX/node_modules"
        fi
        ;;
    install)
        selection=$(jq -r '.dependencies["@deepseek-ai/dsh"]' package.json)
        selection=${STUB_INSTALLED_VERSION:-$selection}
        dir="node_modules/.pnpm/@deepseek-ai+dsh@$selection/node_modules/@deepseek-ai/dsh"
        mkdir -p "$dir/lib" "node_modules/@deepseek-ai" node_modules/.pnpm
        manifest() {
            printf '{"name":"@deepseek-ai/dsh","version":"%s","bin":%s}\n' "$selection" "$1" >"$dir/package.json"
        }
        case ${STUB_LAYOUT:-ok} in
            ok | private | bin-private)
                manifest '{"dsh":"lib/bin.js"}'
                printf '#!/usr/bin/env node\nconsole.log("stub dsh")\n' >"$dir/lib/bin.js"
                ;;
            badmap)
                manifest '{"dsh":"lib/other.js"}'
                printf '#!/usr/bin/env node\n' >"$dir/lib/other.js"
                ;;
            missing)
                manifest '{"dsh":"lib/bin.js"}'
                ;;
            no-package)
                manifest '{"dsh":"lib/bin.js"}'
                ;;
            escape)
                manifest '{"dsh":"lib/bin.js"}'
                ln -s "$STUB_OUTSIDE/sentinel" "$dir/lib/bin.js"
                ;;
            *) echo "stub pnpm: unknown layout ${STUB_LAYOUT}" >&2; exit 5 ;;
        esac
        # Captured before any layout removal, so a row can state what was staged even when the
        # package is gone by the time the checker runs.
        payload_manifest=$(cat "$dir/package.json")
        payload_bins=$(ls -1 "$dir/lib" 2>/dev/null | tr '\n' ' ')
        payload_symlink=''
        [ -L "$dir/lib/bin.js" ] && payload_symlink=$(readlink "$dir/lib/bin.js")
        ln -s "$PWD/$dir" "node_modules/@deepseek-ai/dsh"
        printf 'hoistPattern:\n' >node_modules/.modules.yaml
        # The package is gone by the time the checker runs, and the manifest that was staged
        # is recorded: that is the shape where the ENOENT names package.json, not a bin target.
        if [ "${STUB_LAYOUT:-ok}" = no-package ]; then
            rm -rf "$dir"
        fi
        # The two shapes the checker's forbidden-package-manager walk is about: a private
        # *package*, and a .bin entry with no package behind it. A row that planted only one of
        # them would leave the other reachable and unasserted.
        if [ "${STUB_LAYOUT:-ok}" = private ]; then
            mkdir -p node_modules/pnpm
            printf '{"name":"pnpm","version":"11.11.0"}\n' >node_modules/pnpm/package.json
        fi
        if [ "${STUB_LAYOUT:-ok}" = bin-private ]; then
            mkdir -p node_modules/.bin
            printf '#!/usr/bin/env node\n' >node_modules/.bin/pnpm
        fi
        # What this manager actually installed, so a layout row can state the payload the
        # checker was handed instead of assuming it. The facts name the call that produced
        # them: binding them to "whatever block closed last" let a fact land on the identity
        # call while the install call had none (review, round 8).
        {
            printf 'fact-call=%s\n' "$call"
            printf 'payload-manifest=%s\n' "$payload_manifest"
            printf 'payload-bin-entries=%s\n' "$payload_bins"
            printf 'payload-bin-symlink=%s\n' "$payload_symlink"
            printf 'payload-dir=%s\n' "$dir"
            case ${STUB_LAYOUT:-ok} in
                private) printf 'private-manager=%s\n' "$PWD/node_modules/pnpm" ;;
                bin-private) printf 'private-manager=%s\n' "$PWD/node_modules/.bin/pnpm" ;;
                *) printf 'private-manager=\n' ;;
            esac
            printf 'fact-end=%s\n' "$call"
        } >>"$record_env"
        if [ "${STUB_FAIL_INSTALL:-0}" = 1 ]; then
            mkdir -p node_modules/partial-payload
            echo 'stub pnpm: install failed' >&2
            exit 7
        fi
        if [ -n "${STUB_SLEEP:-}" ]; then
            # The pid file is written once the payload is complete and the install is about to
            # block, so a case can interrupt the install rather than its startup.
            printf '%s' "$$" >"$record_pid"
            sleep "$STUB_SLEEP"
            echo 'stub pnpm: install failed after tree creation' >&2
            exit 7
        fi
        ;;
    *)
        echo "stub pnpm: unhandled invocation: $*" >&2
        exit 9
        ;;
esac
`

// recordPaths are the four destinations the fake manager writes: this invocation's argv, its
// environment blocks, the staged selection and the pid of a blocked call. They are the fixture's,
// baked into the program when it is written, and no environment names them (#284 review).
type recordPaths struct {
	argv  string
	env   string
	stage string
	pid   string
}

// program is this suite's fake manager with the four destinations baked in, quoted for the shell.
func (p recordPaths) program() string {
	return strings.NewReplacer(
		"@@ARGV@@", shellQuote(p.argv),
		"@@ENV@@", shellQuote(p.env),
		"@@STAGE@@", shellQuote(p.stage),
		"@@PID@@", shellQuote(p.pid),
	).Replace(fakeManagerTemplate)
}

// shellQuote is one shell word for a path this package chose: single quotes, with an embedded
// single quote closed and reopened, so a temporary root containing one cannot become two words.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
