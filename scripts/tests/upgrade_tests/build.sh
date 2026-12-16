#!/usr/bin/env bash

# Sourced by live_binary_upgrade.sh. Clone locally before adding detached worktrees
# so Git metadata in the source repositories stays untouched.
resolve_commit() {
  local repo=$1 ref=$2
  git -C "$repo" rev-parse --verify --quiet "refs/remotes/origin/$ref^{commit}" ||
    git -C "$repo" rev-parse --verify --end-of-options "$ref^{commit}"
}

record_binary() {
  local phase=$1 name=$2 ref=$3 commit=$4 binary=$5 digest
  digest=$(sha256sum < "$binary")
  printf '%s\t%s\t%s\t%s\t%s\n' \
    "$phase" "$name" "$ref" "$commit" "${digest%% *}" | tee -a "$run/builds.tsv"
  go version -m "$binary" > "$run/logs/version-$phase-$name.txt"
}

stage_old_daemon() {
  local binary=$1 digest metadata
  cp -- "$old_daemon_path" "$binary"
  digest=$(sha256sum < "$binary")
  [[ "${digest%% *}" == "$old_daemon_sha256" ]] || fail "Old daemon SHA-256 mismatch"

  metadata=$(go version -m "$binary")
  grep -Fxq $'\tpath\tgithub.com/Fairblock/fairyring/cmd/fairyringd' <<< "$metadata" &&
    grep -Fxq $'\tbuild\tvcs.revision='"$old_daemon_commit" <<< "$metadata" &&
    grep -Fxq $'\tbuild\tvcs.modified=false' <<< "$metadata" ||
    fail "Old daemon build metadata does not match the expected clean Fairyring revision"

  chmod 500 "$binary"
  record_binary old fairyringd verified-artifact "$old_daemon_commit" "$binary"
}

build_binaries() {
  local name repo commit ref phase default_ref ref_variable package mirror tree binary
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
      binary="$run/bin/$phase/$name"
      if [[ "$phase/$name" == old/fairyringd && -n "$old_daemon_path" ]]; then
        stage_old_daemon "$binary"
        continue
      fi

      default_ref=$old_ref
      [[ "$phase" == old ]] || default_ref=$new_ref
      ref_variable="${phase^^}_${name^^}_REF"
      ref=${!ref_variable:-$default_ref}
      commit=$(resolve_commit "$repo" "$ref")
      tree="$run/worktrees/$phase/$name"
      git -C "$mirror" worktree add --quiet --detach "$tree" "$commit"
      printf 'Building %s %s at %s\n' "$phase" "$name" "$commit"
      if ! (cd "$tree" && GOWORK=off GOFLAGS= timeout "$build_timeout" \
        go build -mod=readonly -trimpath -buildvcs=true -tags=netgo -o "$binary" "$package") \
        > "$run/logs/build-$phase-$name.log" 2>&1; then
        tail -n 40 "$run/logs/build-$phase-$name.log" >&2
        return 1
      fi
      record_binary "$phase" "$name" "$ref" "$commit" "$binary"
    done
  done
}

build_stopped_state() {
  local repo="$repos/fairyring" mirror="$run/sources/fairyring"
  local tree="$run/worktrees/old/fairyringd" binary="$run/bin/stopped-state"
  local ref commit
  if [[ -n "$inspector_ref" ]]; then
    [[ -d "$repo" ]] || repo=$mirror
    ref=$inspector_ref
    commit=$(resolve_commit "$repo" "$ref")
    tree="$run/worktrees/inspector/fairyring"
    git -C "$mirror" worktree add --quiet --detach "$tree" "$commit"
  else
    ref=${OLD_FAIRYRINGD_REF:-$old_ref}
    commit=$(git -C "$tree" rev-parse HEAD)
  fi
  (cd "$tree" && GOWORK=off GOFLAGS= timeout "$build_timeout" \
    go build -mod=readonly -trimpath -o "$binary" "$script_dir/stopped_state.go") \
    > "$run/logs/build-stopped-state.log" 2>&1 ||
    fail "Could not build read-only stopped-state inspector"
  record_binary inspector stopped-state "$ref" "$commit" "$binary"
}
