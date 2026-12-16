#!/usr/bin/env bash

# Sourced by live_binary_upgrade.sh. Clone locally before adding detached worktrees
# so Git metadata in the source repositories stays untouched.
build_binaries() {
  local name repo commit ref phase package mirror tree binary
  printf 'phase\tbinary\tref\tcommit\tsha256\n' > "$run/builds.tsv"
  go version | tee "$run/go-version.txt"
  for name in fairyringd fairyringclient ShareGenerationClient; do
    case "$name" in
      fairyringd) repo=fairyring; package=./cmd/fairyringd ;;
      *) repo=$name; package=. ;;
    esac
    mirror="$run/sources/$repo"
    if [[ -d "$repos/$repo" ]]; then
      timeout "$build_timeout" git clone --quiet --shared --no-checkout -- "$repos/$repo" "$mirror"
      repo="$repos/$repo"
    else
      timeout "$build_timeout" git clone --quiet --no-checkout -- "git@github.com:Fairblock/$repo.git" "$mirror"
      repo=$mirror
    fi
    for phase in old new; do
      ref=$old_ref
      [[ "$phase" == old ]] || ref=$new_ref
      commit=$(git -C "$repo" rev-parse --verify --quiet "refs/remotes/origin/$ref^{commit}" ||
        git -C "$repo" rev-parse --verify --end-of-options "$ref^{commit}")
      tree="$run/worktrees/$phase/$name"
      binary="$run/bin/$phase/$name"
      git -C "$mirror" worktree add --quiet --detach "$tree" "$commit"
      printf 'Building %s %s at %s\n' "$phase" "$name" "$commit"
      if ! (cd "$tree" && GOWORK=off GOFLAGS= timeout "$build_timeout" \
        go build -mod=readonly -trimpath -buildvcs=true -tags=netgo -o "$binary" "$package") \
        > "$run/logs/build-$phase-$name.log" 2>&1; then
        tail -n 40 "$run/logs/build-$phase-$name.log" >&2
        return 1
      fi
      printf '%s\t%s\t%s\t%s\t%s\n' "$phase" "$name" "$ref" "$commit" "$(sha256sum "$binary" | cut -d ' ' -f 1)" | tee -a "$run/builds.tsv"
      go version -m "$binary" > "$run/logs/version-$phase-$name.txt"
    done
  done
}
