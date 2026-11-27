#!/bin/bash
# Publish everything build.bash put in bin/ as a GitHub release of this
# repo (origin), tagged with the version in internal/version/version.go,
# e.g. "0.7.0", the tag style of the earlier releases.
#   - no release with that tag yet: creates it on the current commit,
#     which must already be pushed (the tag is made on GitHub)
#   - the release exists already: replaces its files with the ones in bin/
#     (gh --clobber), title and notes stay unless -t / -n are given
# Every regular file directly in bin/ is uploaded. Folders are skipped:
# bin/IBM3483.app is uploaded as its .tar.gz (a release takes files only).
# Lists the files and asks before anything is published.
#
# usage: ./release.bash [-t title] [-n notes | -F notes-file] [-y]
#   -t  release title (default for a new release: the version)
#   -n  release notes text      -F  release notes from a file
#   -y  do not ask, publish at once
# Requires gh (GitHub CLI), logged in: gh auth login
set -euo pipefail
cd "$(dirname "$0")"

title="" notes="" notes_file="" yes=0
while getopts "t:n:F:y" opt; do
  case "$opt" in
    t) title=$OPTARG ;;
    n) notes=$OPTARG ;;
    F) notes_file=$OPTARG ;;
    y) yes=1 ;;
    *) echo "usage: $0 [-t title] [-n notes | -F notes-file] [-y]" >&2; exit 1 ;;
  esac
done
[ -z "$notes_file" ] || [ -f "$notes_file" ] ||
  { echo "error: notes file $notes_file not found" >&2; exit 1; }

# --- checks ---------------------------------------------------------------
command -v gh >/dev/null || { echo "error: gh not found (brew install gh)" >&2; exit 1; }
gh auth status >/dev/null 2>&1 || { echo "error: gh is not logged in (gh auth login)" >&2; exit 1; }
VERSION="$(sed -n 's/^const Number = "\(.*\)"$/\1/p' internal/version/version.go)"
[ -n "$VERSION" ] || { echo "error: no version in internal/version/version.go" >&2; exit 1; }

# the files to upload: regular files in bin/, not dot files (.DS_Store)
files=()
for f in bin/*; do
  [ -f "$f" ] && files+=("$f")
done
[ ${#files[@]} -gt 0 ] || { echo "error: bin/ is empty, run ./build.bash first" >&2; exit 1; }

# bin/ must be the build of THIS version: a versioned file of another
# version means the version was bumped (or bin/ mixed) without a rebuild
stale=0
for f in "${files[@]}"; do
  case "$(basename "$f")" in
    *-[0-9]*.[0-9]*.[0-9]*-*)
      case "$(basename "$f")" in
        *"-$VERSION-"*) ;;
        *) echo "error: $f is not version $VERSION" >&2; stale=1 ;;
      esac ;;
  esac
done
ls bin/*"-$VERSION-"* >/dev/null 2>&1 ||
  { echo "error: no files of version $VERSION in bin/" >&2; stale=1; }
[ "$stale" = 0 ] || { echo "run ./build.bash to rebuild bin/" >&2; exit 1; }

# uncommitted changes are not in the release's source (but may be in bin/)
if [ -n "$(git status --porcelain)" ]; then
  echo "warning: the working tree has uncommitted changes" >&2
fi

exists=0
gh release view "$VERSION" >/dev/null 2>&1 && exists=1
commit=$(git rev-parse HEAD)
if [ "$exists" = 0 ]; then
  # GitHub makes the tag on the commit, so the commit must be on GitHub
  git fetch -q origin
  if [ -z "$(git branch -r --contains "$commit" 2>/dev/null)" ]; then
    echo "error: commit $(git rev-parse --short HEAD) is not pushed yet (git push)" >&2
    exit 1
  fi
fi

# --- confirm --------------------------------------------------------------
if [ "$exists" = 1 ]; then
  echo "Release $VERSION exists: replacing its files with:"
else
  echo "New release $VERSION on commit $(git rev-parse --short HEAD) with:"
fi
for f in "${files[@]}"; do
  printf '  %-44s %6s\n' "$f" "$(du -h "$f" | cut -f1)"
done
if [ "$yes" = 0 ]; then
  read -r -p "Publish to GitHub? [y/N] " ok
  case "$ok" in y | Y | yes) ;; *) echo "nothing published"; exit 1 ;; esac
fi

# --- publish --------------------------------------------------------------
# note args are built once and used for create or edit
note_args=()
[ -n "$notes" ] && note_args=(--notes "$notes")
[ -n "$notes_file" ] && note_args=(--notes-file "$notes_file")
if [ "$exists" = 1 ]; then
  gh release upload "$VERSION" "${files[@]}" --clobber
  # title / notes only change when asked for
  edit_args=("${note_args[@]+"${note_args[@]}"}")
  [ -n "$title" ] && edit_args+=(--title "$title")
  [ ${#edit_args[@]} -eq 0 ] || gh release edit "$VERSION" "${edit_args[@]}"
else
  [ ${#note_args[@]} -gt 0 ] || note_args=(--notes "")
  gh release create "$VERSION" "${files[@]}" --target "$commit" \
    --title "${title:-$VERSION}" "${note_args[@]}"
fi
echo "released: $(gh release view "$VERSION" --json url -q .url)"
