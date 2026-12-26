#!/bin/sh
# release-gate.sh checks that a commit can become a release: the commit is on
# the branch main, and the workflows of its push to main are green. The first
# job of the release workflow runs it, before it builds or publishes a file.
#
# Usage:
#   scripts/release-gate.sh [-t MINUTES] [-o WORKFLOW]... COMMIT
#
#   -t MINUTES   how long the script waits for a run that is not complete. The
#                default is 180.
#   -o WORKFLOW  a workflow file, for example e2e-vz.yml, that tests nothing
#                of this release. The script does not wait for it, and shows a
#                warning when it is not green.
#
# The workflow ci.yml runs for each push to main, so it must have a run. The
# other workflows run only when their files change. Each of them that ran for
# this push must also be green. When GitHub runs a workflow again (Re-run
# failed jobs), only the last result counts.
#
# The run of e2e-vz.yml has the result "cancelled" when one Mac of GitHub
# stopped, also when its tests passed on another Mac later. For such a run,
# the result of its last job counts: that job reads the results of all tests.
#
# The script needs the GitHub CLI (gh) with the permission to read the
# contents and the workflow runs (GH_TOKEN), and GITHUB_REPOSITORY
# (OWNER/NAME). RELEASE_GATE_POLL is the time between two requests in seconds.
#
# The exit code is 0 when the commit can become a release, 1 when it cannot,
# and 2 for bad arguments.

set -eu

usage() {
	echo "usage: scripts/release-gate.sh [-t MINUTES] [-o WORKFLOW]... COMMIT" >&2
	exit 2
}

fail() {
	echo "release-gate: $*" >&2
	exit 1
}

minutes=180
optional=" "
while getopts "t:o:" opt; do
	case "$opt" in
	t) minutes=$OPTARG ;;
	o) optional="$optional$OPTARG " ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ "$#" -eq 1 ] || usage
commit=$1
case "$minutes" in "" | *[!0-9]*) usage ;; esac
case "$commit" in "" | *[!0-9a-f]*) usage ;; esac
repo=${GITHUB_REPOSITORY:?set GITHUB_REPOSITORY to OWNER/NAME}
poll=${RELEASE_GATE_POLL:-60}

# GitHub compares main with the commit. "behind" and "identical" mean that
# main has the commit.
state=$(gh api "repos/$repo/compare/main...$commit" --jq .status) ||
	fail "cannot compare the commit $commit with the branch main"
case "$state" in
behind | identical) ;;
*) fail "the commit $commit is not on the branch main. Delete the tag, merge the change into main, and make the tag on the merged commit." ;;
esac

# runs prints one line for each workflow of the push: the file, the status, the
# result and the address of its newest run. A pipe hides the exit code of gh, so
# gh runs before it.
runs() {
	all=$(gh api --paginate "repos/$repo/actions/runs?head_sha=$commit&branch=main&event=push&per_page=100" \
		--jq '.workflow_runs[] | [.run_number, (.path | sub("@.*"; "") | sub(".*/"; "")), .status, (.conclusion // "-"), .html_url] | @tsv') ||
		return 1
	printf '%s\n' "$all" | sort -k1,1nr | awk 'NF && !seen[$2]++ { print $2, $3, $4, $5 }'
}

# mac_tests_passed tells if the last job of the run of e2e-vz.yml with the
# address $1 is green. The job does not run when a person cancels the run.
mac_tests_passed() {
	jobs=$(gh api --paginate "repos/$repo/actions/runs/${1##*/}/jobs?per_page=100" \
		--jq '.jobs[] | [.name, (.conclusion // "-")] | @tsv') ||
		return 1
	printf '%s\n' "$jobs" | grep -qx "End-to-end tests (vz)	success"
}

end=$(($(date +%s) + minutes * 60))
errors=0
while :; do
	waiting="" failed="" ci=""
	if list=$(runs); then
		errors=0
	else
		# One failed request does not stop a long wait.
		errors=$((errors + 1))
		[ "$errors" -lt 5 ] || fail "cannot read the workflow runs of $commit"
		waiting=" the-answer-of-GitHub"
		list=""
	fi
	while read -r file status result url; do
		[ -n "$file" ] || continue
		[ "$file" != ci.yml ] || ci=1
		case "$optional" in *" $file "*) continue ;; esac
		if [ "$status" != completed ]; then
			waiting="$waiting $file"
			continue
		fi
		if [ "$file $result" = "e2e-vz.yml cancelled" ] && mac_tests_passed "$url"; then
			result=success
		fi
		case "$result" in
		success | skipped | neutral) ;;
		*) failed="$failed
  $file: $result, $url" ;;
		esac
	done <<LIST
$list
LIST
	[ -z "$failed" ] || fail "these workflows are not green for the commit $commit:$failed
Correct the cause, or run the failed jobs again (Re-run failed jobs). Then run the failed job of the release again."
	if [ -z "$waiting" ]; then
		[ -z "$ci" ] || break
		waiting=" ci.yml"
	fi
	[ "$(date +%s)" -lt "$end" ] ||
		fail "after $minutes minutes, these workflows have no result for the commit $commit:$waiting. When they are complete, run the failed job of the release again."
	echo "release-gate: wait for$waiting"
	sleep "$poll"
done

while read -r file status result url; do
	case "$optional" in *" $file "*) ;; *) continue ;; esac
	if [ "$file $status $result" = "e2e-vz.yml completed cancelled" ] && mac_tests_passed "$url"; then
		result=success
	fi
	if [ "$status $result" != "completed success" ]; then
		echo "::warning title=$file is not green::$file ($status, $result) does not stop this release, because it tests nothing of it: $url"
	fi
done <<LIST
$list
LIST
echo "release-gate: the commit $commit is on main, and its checks are green"
