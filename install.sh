#!/bin/sh
# Installs the string CLI on macOS or Linux, then runs `string init` to give
# the coding agents on this machine the string-cli skill.
#
#   curl -fsSL https://raw.githubusercontent.com/usestring/cli/main/install.sh | sh
#
# Arguments after `sh -s --` go to `string init`, e.g. `--agent claude-code`;
# `--no-init` skips it. STRING_VERSION installs that release, as 0.3.0 or
# v0.3.0, instead of the latest, and pins this copy to it. STRING_INSTALL_DIR
# sets where the binary goes (default: ~/.local/bin).
#
# Releases come from https://cli.usestring.ai, or from the GitHub release when
# that host fails in any way: without a word when it only lacks the release,
# and with the reason otherwise. STRING_DOWNLOAD_URL replaces the host, with no
# fallback, for tests and rehearsals. Wherever a release comes from, its
# manifest.json must carry a signature by a release key written below, and
# the archive must match the manifest; a release without one is refused. The
# signature is checked with openssl, or with perl where openssl cannot.
#
# Everything runs from main, at the end, so that a download cut short runs
# nothing, and so that no command reads the rest of this script from stdin.
set -eu

github="https://github.com/usestring/cli/releases"

fail() {
  echo "install.sh: $*" >&2
  exit 1
}

# release_version prints $1 without a leading v when it names a release, such
# as 0.3.0 or 0.3.0-rc.1, and fails otherwise. A version goes into URLs.
release_version() {
  v="${1#v}"
  case "$v" in
    "" | *[!0-9A-Za-z.-]*) return 1 ;;
  esac
  printf '%s\n' "$v" | grep -Eq '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$' || return 1
  printf '%s\n' "$v"
}

# fetch downloads $1 to $2 within five minutes, so that a stalled transfer
# ends. From an https URL it follows redirects over https only. When it cannot
# download, it says why in $problem, with curl's reason, rather than leaving
# curl to print a line of its own, and sets $missing if the answer was 404.
fetch() {
  url="$1"
  out="$2"
  missing=
  set --
  case "$url" in
    https://*) set -- --proto =https --proto-redir =https ;;
  esac
  if answer="$(curl -fsSL --connect-timeout 15 --max-time 300 "$@" -w '%{http_code}' -o "$out" "$url" 2>"$tmp/curl-error")"; then
    return 0
  fi
  reason="$(sed -n 's/^curl: ([0-9]*) //p' "$tmp/curl-error" | tail -n 1)"
  problem="could not download $url${reason:+ ($reason)}"
  # The status itself, because curl's reason words it differently from one
  # version to the next: older ones add its name, as in "404 Not Found".
  if [ "$answer" = 404 ]; then
    missing=yes
  fi
  return 1
}

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{ print $1 }'
  else
    shasum -a 256 "$1" | awk '{ print $1 }'
  fi
}

# keys are the public halves of the release signing keys, the same as in
# internal/release/keys.go: the primary, which signs each release, and the
# offline recovery key. A release is installed only when its manifest.json is
# signed by one of them, so a host that serves the archives cannot also vouch
# for them.
keys="HpinDszqZdtimdM3DWhfw7JmvhSkPoyJyIDDOeT+Kic= O00P8bXslzH25MESmHNyXjA87b5JY9UTYibUsqB2ecU="

# probe_key signed "probe" as probe_signature. openssl is used only when it
# verifies this, since some builds, such as the LibreSSL in macOS, lack
# Ed25519 or the options used here.
probe_key="T43pZeEOkSNAGy2vBmz4CMHlriGC4V/dlKVrhN0uu74="
probe_signature="3rVc5qNlraCENpmpw0+Qz6MJUqVhaFjEX6TwU9qP/oBv4E1TocyAXtBwbKuYJvpyI7zoiXZMRJieSsF2HQJ0CA=="

# ed25519_pl checks signatures where openssl cannot: RFC 8032 verification in
# perl's core modules, which macOS and most Linux systems ship. Its arguments
# are the message's file, the signatures' file, with one base64 signature a
# line, and the base64 public keys. It prints "verified" when any signature
# is any key's, and otherwise exits 1.
# shellcheck disable=SC2016 # perl code, not shell
ed25519_pl='
use strict;
use Math::BigInt try => "GMP,LTM";
use Digest::SHA qw(sha512);
use MIME::Base64 qw(decode_base64);
my ($mf, $sf, @keys) = @ARGV;
sub slurp { open(my $h, "<", $_[0]) or exit 1; binmode $h; local $/; my $d = <$h>; close $h; defined $d ? $d : "" }
my $msg = slurp($mf);
my $two = Math::BigInt->new(2);
my $p = $two->copy->bpow(255)->bsub(19);
my $q = $two->copy->bpow(252)->badd("27742317777372353535851937790883648493");
sub md { $_[0]->copy->bmod($p) }
sub inv { $_[0]->copy->bmodpow($p - 2, $p) }
my $d = md(Math::BigInt->new(-121665) * inv(Math::BigInt->new(121666)));
my $i = $two->copy->bmodpow(($p - 1) / 4, $p);
sub num { Math::BigInt->new("0x" . unpack("H*", scalar reverse $_[0])) }
sub xof {
  my ($y, $sign) = @_;
  return undef if $y >= $p;
  my $x2 = md(($y * $y - 1) * inv($d * $y * $y + 1));
  if ($x2->is_zero) { return $sign ? undef : Math::BigInt->bzero }
  my $x = $x2->copy->bmodpow(($p + 3) / 8, $p);
  $x = md($x * $i) unless md($x * $x - $x2)->is_zero;
  return undef unless md($x * $x - $x2)->is_zero;
  $x = $p - $x if ($x->is_odd ? 1 : 0) != $sign;
  return $x;
}
sub pt {
  my $y = num($_[0]);
  my $sign = $y->copy->brsft(255)->numify;
  $y = $y->copy->bsub($two->copy->bpow(255)) if $sign;
  my $x = xof($y, $sign);
  return undef unless defined $x;
  return [$x, $y, Math::BigInt->bone, md($x * $y)];
}
sub add {
  my ($P, $Q) = @_;
  my $a = md(($P->[1] - $P->[0]) * ($Q->[1] - $Q->[0]));
  my $b = md(($P->[1] + $P->[0]) * ($Q->[1] + $Q->[0]));
  my $c = md($P->[3] * 2 * $d * $Q->[3]);
  my $e = md($P->[2] * 2 * $Q->[2]);
  my ($E, $F, $G, $H) = ($b - $a, $e - $c, $e + $c, $b + $a);
  return [md($E * $F), md($G * $H), md($F * $G), md($E * $H)];
}
sub mul {
  my ($s, $P) = @_;
  my $Q = [Math::BigInt->bzero, Math::BigInt->bone, Math::BigInt->bone, Math::BigInt->bzero];
  for my $bit (split //, substr($s->as_bin, 2)) { $Q = add($Q, $Q); $Q = add($Q, $P) if $bit }
  return $Q;
}
sub same { md($_[0][0] * $_[1][2] - $_[1][0] * $_[0][2])->is_zero && md($_[0][1] * $_[1][2] - $_[1][1] * $_[0][2])->is_zero }
my $gy = md(4 * inv(Math::BigInt->new(5)));
my $gx = xof($gy, 0);
my $B = [$gx, $gy, Math::BigInt->bone, md($gx * $gy)];
sub ok {
  my ($k, $sig) = @_;
  return 0 unless length($k) == 32 && length($sig) == 64;
  my $A = pt($k) or return 0;
  my $R = pt(substr($sig, 0, 32)) or return 0;
  my $s = num(substr($sig, 32));
  return 0 if $s >= $q;
  my $h = num(sha512(substr($sig, 0, 32) . $k . $msg))->bmod($q);
  return same(mul($s, $B), add($R, mul($h, $A)));
}
for my $line (split /\n/, slurp($sf)) {
  $line =~ s/\s+//g;
  next unless length $line;
  for my $k (@keys) { if (ok(decode_base64($k), decode_base64($line))) { print "verified\n"; exit 0 } }
}
exit 1
'

# openssl_verifies says whether the base64 signature in file $2 is key $1's
# over the file $3, by openssl.
openssl_verifies() {
  {
    echo "-----BEGIN PUBLIC KEY-----"
    # The DER prefix of an Ed25519 public key, then the key.
    echo "MCowBQYDK2VwAyEA$1"
    echo "-----END PUBLIC KEY-----"
  } >"$tmp/key.pem"
  rm -f "$tmp/signature.bin"
  openssl base64 -d -A -in "$2" -out "$tmp/signature.bin" >/dev/null 2>&1 || return 1
  [ -s "$tmp/signature.bin" ] || return 1
  openssl pkeyutl -verify -pubin -inkey "$tmp/key.pem" -rawin -in "$3" -sigfile "$tmp/signature.bin" >/dev/null 2>&1
}

# choose_verifier sets $verifier to openssl, when it checks Ed25519 here, or
# else perl, or fails: nothing is installed without a signature checked.
choose_verifier() {
  printf 'probe' >"$tmp/probe"
  printf '%s\n' "$probe_signature" >"$tmp/probe.sig"
  if command -v openssl >/dev/null 2>&1 && openssl_verifies "$probe_key" "$tmp/probe.sig" "$tmp/probe"; then
    verifier=openssl
  elif command -v perl >/dev/null 2>&1 && perl -e 'use Math::BigInt; use Digest::SHA; use MIME::Base64;' >/dev/null 2>&1; then
    verifier=perl
  else
    fail "install.sh checks each release's signature with OpenSSL 1.1.1 or later, or with perl, and found neither; install one of them (for example the openssl package) and run install.sh again"
  fi
}

# signed says whether a line of $tmp/manifest.json.sig is the signature of a
# trusted key over $tmp/manifest.json. It sets $problem when it cannot tell.
signed() {
  if [ "$verifier" = perl ]; then
    # shellcheck disable=SC2086 # one argument a key
    said="$(perl -e "$ed25519_pl" "$tmp/manifest.json" "$tmp/manifest.json.sig" $keys 2>/dev/null)" && [ "$said" = verified ]
    return
  fi
  while IFS= read -r line || [ -n "$line" ]; do
    line="$(printf '%s' "$line" | tr -d ' \t\r')"
    [ -n "$line" ] || continue
    printf '%s\n' "$line" >"$tmp/line.sig"
    for key in $keys; do
      if openssl_verifies "$key" "$tmp/line.sig" "$tmp/manifest.json"; then
        return 0
      fi
    done
  done <"$tmp/manifest.json.sig"
  return 1
}

# manifest_value prints field $1 of the manifest's entry for this platform,
# or with $1 set to version, the release's version. The manifest is the
# indented JSON the release workflow writes, and read only once its signature
# has been checked.
manifest_value() {
  awk -v platform="\"${os}_${arch}\":" -v field="\"$1\":" '
    $1 == platform && $2 == "{" { inside = 1; next }
    inside && ($1 == "}" || $1 == "},") { inside = 0; next }
    (inside || (field == "\"version\":" && !seen)) && $1 == field {
      value = $2
      sub(/,$/, "", value)
      gsub(/"/, "", value)
      print value
      if (!inside) seen = 1
    }
  ' "$tmp/manifest.json"
}

# download fetches the release's signed manifest.json from $1, checks its
# signature, then fetches the archive and checks it against the manifest, and
# unpacks the binary to $tmp/string. It returns nonzero with the reason in
# $problem, so that the caller can try elsewhere.
download() {
  rm -f "$tmp/$archive" "$tmp/manifest.json" "$tmp/manifest.json.sig" "$tmp/string"
  if ! fetch "$1/manifest.json" "$tmp/manifest.json"; then
    if [ -n "$missing" ]; then
      problem="$1 has no signed manifest.json (releases before 0.3.0 have none), so install.sh cannot check the release"
    fi
    return 1
  fi
  if ! fetch "$1/manifest.json.sig" "$tmp/manifest.json.sig"; then
    if [ -n "$missing" ]; then
      problem="$1 has no manifest.json.sig (releases before 0.3.0 have none), so install.sh cannot check the release's signature"
    fi
    return 1
  fi
  if ! signed; then
    problem="$1/manifest.json is not signed by a String release key, so install.sh will not install it"
    return 1
  fi
  listed="$(manifest_value version | sed -n 1p)"
  if [ -n "$version" ] && [ "$listed" != "$version" ]; then
    problem="$1/manifest.json is the manifest of ${listed:-no version}, not $version"
    return 1
  fi
  if ! version="$(release_version "$listed")"; then
    problem="$1/manifest.json names no release"
    return 1
  fi
  if [ "$(manifest_value name)" != "$archive" ]; then
    problem="$1/manifest.json lists no $archive"
    return 1
  fi
  fetch "$1/$archive" "$tmp/$archive" || return 1
  if [ "$(manifest_value sha256)" != "$(sha256 "$tmp/$archive")" ] ||
    [ "$(manifest_value size)" != "$(wc -c <"$tmp/$archive" | tr -d ' ')" ]; then
    problem="$1/$archive does not match its signed manifest.json"
    return 1
  fi
  if ! tar -xzf "$tmp/$archive" -C "$tmp" string; then
    problem="could not unpack string from $1/$archive"
    return 1
  fi
}

# from_host downloads $version, or the release $host/stable names, from $host.
# With $1 set to stable, a pre-release named there counts as the host lacking
# the release: while a release is rehearsed, the default host's /stable can
# name one, which only STRING_VERSION or STRING_DOWNLOAD_URL installs.
from_host() {
  if [ -z "$version" ]; then
    fetch "$host/stable" "$tmp/stable" || return 1
    if ! version="$(release_version "$(sed -n 1p "$tmp/stable")")"; then
      version=
      problem="$host/stable does not name a release"
      return 1
    fi
    case "$version" in
      *-*)
        if [ "$1" = stable ]; then
          problem="$host/stable names $version, a pre-release"
          missing=yes
          version=
          return 1
        fi
        ;;
    esac
  fi
  download "$host/v$version"
}

from_github() {
  if [ -n "$version" ]; then
    download "$github/download/v$version"
  else
    download "$github/latest/download"
  fi
}

cleanup() {
  if [ -n "${part:-}" ]; then rm -f "$part"; fi
  if [ -n "${tmp:-}" ]; then rm -rf "$tmp"; fi
}

main() {
  init=yes
  for arg do
    shift
    if [ "$arg" = --no-init ]; then
      init=
    else
      set -- "$@" "$arg"
    fi
  done

  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    MINGW* | MSYS* | CYGWIN*) fail "this is Windows; install string from PowerShell instead: irm https://raw.githubusercontent.com/usestring/cli/main/install.ps1 | iex" ;;
    *) fail "unsupported system $(uname -s)" ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) fail "unsupported architecture $(uname -m)" ;;
  esac
  # A shell under Rosetta sees an Intel Mac, where the Arm build runs natively.
  if [ "$os" = darwin ] && [ "$arch" = amd64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null)" = 1 ]; then
    arch=arm64
  fi
  for tool in curl tar awk; do
    command -v "$tool" >/dev/null 2>&1 || fail "install.sh needs $tool"
  done
  command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1 || fail "install.sh needs sha256sum or shasum"

  version=
  pinned=
  if [ -n "${STRING_VERSION:-}" ]; then
    version="$(release_version "$STRING_VERSION")" || fail "STRING_VERSION is $STRING_VERSION, which names no release; use one such as 0.3.0"
    pinned=yes
  fi
  install_dir="${STRING_INSTALL_DIR:-$HOME/.local/bin}"
  archive="string_${os}_${arch}.tar.gz"

  tmp="$(mktemp -d)"
  part=
  trap cleanup EXIT
  trap 'exit 1' HUP INT TERM
  choose_verifier

  if [ -n "${STRING_DOWNLOAD_URL:-}" ]; then
    host="${STRING_DOWNLOAD_URL%/}"
    from_host any || fail "$problem"
  else
    host="https://cli.usestring.ai"
    # Before a release is promoted, and while one is rehearsed, the host lacks
    # what is asked for and GitHub has it, which is not worth a line. Any other
    # failure is, and an install that fails on GitHub too names both reasons.
    if ! from_host stable; then
      if [ -n "$missing" ]; then
        first="$problem"
        from_github || fail "$first; then $problem"
      else
        echo "install.sh: $problem; trying the GitHub release instead" >&2
        from_github || fail "$problem"
      fi
    fi
  fi

  # The binary goes in with a rename inside its directory, which replaces the
  # path and never writes into a file that a running string may be executing.
  mkdir -p "$install_dir" || fail "could not create $install_dir"
  install_dir="$(cd "$install_dir" && pwd)" || fail "could not open $install_dir"
  part="$(mktemp "$install_dir/.string-install.XXXXXX")" || fail "could not write to $install_dir"
  if ! cp "$tmp/string" "$part" || ! chmod 755 "$part"; then
    fail "could not write to $install_dir"
  fi
  reported="$("$part" --version 2>/dev/null)" || fail "the string built for $os/$arch does not run here"
  case "$reported" in
    "string "*) ;;
    *) fail "the string built for $os/$arch does not run here" ;;
  esac
  if [ -n "$version" ] && [ "$reported" != "string $version" ]; then
    fail "the archive for $version holds $reported"
  fi
  mv -f "$part" "$install_dir/string" || fail "could not move string into $install_dir"
  part=
  echo "Installed $reported to $install_dir/string"

  # string update keeps a copy registered this way up to date. A release from
  # before that command fails here, which leaves the copy as it is.
  if [ -n "$pinned" ]; then
    "$install_dir/string" update --register --pin >/dev/null 2>&1 || true
  else
    "$install_dir/string" update --register >/dev/null 2>&1 || true
  fi

  case ":$PATH:" in
    *":$install_dir:"*)
      found="$(command -v string 2>/dev/null || true)"
      if [ -n "$found" ] && [ "$found" != "$install_dir/string" ]; then
        echo "$found comes first on your PATH, so run this one as $install_dir/string, or remove that one."
      fi
      ;;
    *)
      # The line that adds the directory in the login shell's own settings.
      # The user runs it: this script edits none of their files.
      case "${SHELL:-}" in
        */zsh) add="echo 'export PATH=\"$install_dir:\$PATH\"' >> ~/.zshrc" ;;
        */bash)
          # Terminals on macOS start bash as a login shell, which reads
          # .bash_profile and not .bashrc.
          if [ "$os" = darwin ]; then rc=.bash_profile; else rc=.bashrc; fi
          add="echo 'export PATH=\"$install_dir:\$PATH\"' >> ~/$rc"
          ;;
        */fish) add="fish_add_path '$install_dir'" ;;
        *) add= ;;
      esac
      if [ -n "$add" ]; then
        printf '%s is not on your PATH. To add it for new terminals, run:\n\n  %s\n' "$install_dir" "$add"
      else
        echo "Add $install_dir to your PATH to run string from any shell."
      fi
      ;;
  esac

  if [ -z "$init" ]; then
    return 0
  fi
  echo
  PATH="$install_dir:$PATH" "$install_dir/string" init "$@"
}

main "$@"
