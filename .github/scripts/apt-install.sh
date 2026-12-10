#!/bin/sh
# Installs Ubuntu packages on a GitHub-hosted runner. The runner reads its apt
# mirrors from apt-mirrors.txt, and every one is named under Canonical's DNS, which
# has failed while the mirrors themselves stayed up. When the first mirror's name
# does not resolve, independent mirrors of the same archive replace the list. apt
# still checks the archive's signatures with the Ubuntu keyring on the runner.
#
# Some runners also boot with an empty ubuntu.sources (actions/runner-images#15501),
# so apt sees no Ubuntu archive at all. When no Ubuntu source is configured, the
# script writes the stanzas the runner image installs as cloud-init's template:
# both read the mirror list, so the fallback above covers security updates too.
# Without a mirror list they name Ubuntu's archive, as cloud-init's defaults do.
#
# APT_INSTALL_ROOT prefixes the system paths the script reads and writes, for tests.
set -eu
root=${APT_INSTALL_ROOT-}
mirrors=/etc/apt/apt-mirrors.txt
sources=/etc/apt/sources.list.d/ubuntu.sources
primary=$(sed -n '1s|^[^:]*://\([^/]*\)/.*|\1|p' "$root$mirrors" 2>/dev/null || true)
if [ -n "$primary" ] && ! timeout 30 getent hosts "$primary" >/dev/null; then
  echo "::warning::$primary does not resolve; installing from independent Ubuntu mirrors"
  printf 'https://mirrors.edge.kernel.org/ubuntu/\tpriority:1\nhttps://mirror.math.princeton.edu/pub/ubuntu/\tpriority:2\n' |
    sudo tee "$root$mirrors" >/dev/null
fi
if [ ! -s "$root$sources" ] &&
  ! grep -Eqs '^[^#]*(ubuntu\.com/ubuntu|apt-mirrors\.txt)' "$root/etc/apt/sources.list" \
    "$root"/etc/apt/sources.list.d/*.list "$root"/etc/apt/sources.list.d/*.sources; then
  codename=$(sed -n 's/^VERSION_CODENAME=//p' "$root/etc/os-release" 2>/dev/null | tr -d "\"'")
  if [ -z "$codename" ]; then
    echo "::error::No Ubuntu archive source is configured and /etc/os-release names no VERSION_CODENAME"
    exit 1
  fi
  if [ -f "$root$mirrors" ]; then
    archive=mirror+file:$mirrors
    security=$archive
  else
    archive=http://archive.ubuntu.com/ubuntu/
    security=http://security.ubuntu.com/ubuntu/
  fi
  echo "::warning::No Ubuntu archive source is configured (actions/runner-images#15501); writing $sources for $codename"
  sudo tee "$root$sources" >/dev/null <<EOF
Types: deb
URIs: $archive
Suites: $codename $codename-updates $codename-backports
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: $security
Suites: $codename-security
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
EOF
fi
sudo apt-get update
sudo apt-get install -y "$@"
