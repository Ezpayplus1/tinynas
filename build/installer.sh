#!/bin/bash
# Makes the installer branch hold only the Linux installer of the given version, for installing with git clone without building
#   bash build/installer.sh <folder with the files of the Release> <version> [remote]
# The branch always has a single commit, so old files don't pile up in the repo. Other branches and checked-out files aren't touched
set -euo pipefail
DIR=$1 VERSION=$2 REMOTE=${3:-origin}
RUN=tinynas-$VERSION-linux.run
awk -v n="$RUN" '$2 == n' "$DIR/SHA256SUMS" > "$DIR/.run.sum"
[ -s "$DIR/.run.sum" ] || { echo "$RUN not found in SHA256SUMS" >&2; exit 1; }
( cd "$DIR"; sha256sum -c .run.sum )
[ -s "$DIR/licenses.txt" ] || { echo "licenses.txt not found" >&2; exit 1; }

readme() { cat <<R
# TinyNAS $VERSION installer for Linux

\`\`\`bash
sudo sh tinynas-linux.run
\`\`\`

For x86-64 machines with systemd and kernel 5.15 or newer. The guide and the source are in the \`main\` branch, and the sources of the GPL parts are in Release v$VERSION.
These files are made automatically whenever a Release is published. Don't edit them here.
R
}
blob() { git hash-object -w --no-filters "$@"; } # byte for byte, without converting line ends
tree=$({
  printf '100644 blob %s\t.gitattributes\n' "$(printf '*.run binary\n' | blob --stdin)"
  printf '100644 blob %s\tREADME.md\n' "$(readme | blob --stdin)"
  printf '100644 blob %s\tlicenses.txt\n' "$(blob "$DIR/licenses.txt")"
  printf '100755 blob %s\ttinynas-linux.run\n' "$(blob "$DIR/$RUN")"
} | git mktree)
git push --force "$REMOTE" "$(git commit-tree "$tree" -m "TinyNAS $VERSION"):refs/heads/installer"
