#!/bin/sh
# This template is filled with the pinned public key and immutable tag by release CI.
set -eu
release_key='@RELEASE_PUBLIC_KEY@'
release_version='@RELEASE_VERSION@'
release_openssl=openssl
case "$(uname -s)" in Linux) release_os=linux;; Darwin) release_os=darwin; release_openssl=/usr/bin/openssl;; *) echo 'Only Linux and macOS are supported.' >&2; exit 1;; esac
case "$(uname -m)" in x86_64|amd64) release_arch=amd64;; arm64|aarch64) release_arch=arm64;; *) echo 'Only amd64 and arm64 are supported.' >&2; exit 1;; esac
release_temp=$(mktemp -d)
trap 'rm -rf "$release_temp"' EXIT HUP INT TERM
release_name="dirigent-$release_os-$release_arch"
release_url="https://github.com/anovoselnik/dirigent/releases/download/$release_version"
if [ -n "${DIRIGENT_RELEASE_TOKEN:-}" ]; then
  if ! command -v gh >/dev/null 2>&1; then
    echo 'Private-release bootstrap requires GitHub CLI (gh); native updates use the release token directly.' >&2
    exit 1
  fi
  GH_TOKEN="$DIRIGENT_RELEASE_TOKEN" gh release download "$release_version" --repo anovoselnik/dirigent \
    --pattern "$release_name" --pattern "$release_name.sig" --dir "$release_temp"
  mv "$release_temp/$release_name" "$release_temp/dirigent"
  mv "$release_temp/$release_name.sig" "$release_temp/binary.sig"
else
  curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' "$release_url/$release_name" -o "$release_temp/dirigent"
  curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' "$release_url/$release_name.sig" -o "$release_temp/binary.sig"
fi
# The pinned key is base64 DER SubjectPublicKeyInfo for ECDSA P-256.
# Stock macOS LibreSSL and Linux OpenSSL both support SHA-256 ECDSA verification.
printf '%s\n' '-----BEGIN PUBLIC KEY-----' "$release_key" '-----END PUBLIC KEY-----' > "$release_temp/key.pem"
if ! "$release_openssl" dgst -sha256 -verify "$release_temp/key.pem" -signature "$release_temp/binary.sig" "$release_temp/dirigent" >/dev/null 2>&1; then
  echo 'Binary signature verification failed; no unverified binary was executed.' >&2
  exit 1
fi
chmod 500 "$release_temp/dirigent"
exec_status=0
"$release_temp/dirigent" install --version "$release_version" "$@" || exec_status=$?
exit "$exec_status"
