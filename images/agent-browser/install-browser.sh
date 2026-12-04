#!/bin/sh
# Installs the browser desktop of the Ícaro browser image (ADR 0047): Google
# Chrome (Chromium on arm64, where Google ships no Linux Chrome), the
# matching chromedriver, Playwright and its MCP server, and a light desktop
# (Xvfb, openbox, x11vnc, xterm, fonts). Run as root by the Dockerfile.
#
# Inputs and how each is verified:
#   Chrome      Google's apt repository, its signing key checked against
#               GOOGLE_KEY_FINGERPRINT before apt trusts it. Google keeps
#               only the current release in the repository, so the version
#               is whatever is current at build time (CHROME_VERSION pins
#               it while that version is still published); the released
#               image is pinned by digest.
#   chromedriver Chrome for Testing, the build matching the installed
#               Chrome exactly, over HTTPS; its SHA-256 is recorded in
#               /usr/local/share/icaro/browser-versions.
#   npm         playwright and @playwright/mcp at exact versions, with no
#               browser download (they drive the installed Chrome).
set -eu

: "${GOOGLE_KEY_FINGERPRINT:=EB4C1BFD4F042F6DDDCCEC917721F63BD38B4796}"
: "${CHROME_VERSION:=}"
: "${PLAYWRIGHT_VERSION:?}"
: "${PLAYWRIGHT_MCP_VERSION:?}"
arch="${TARGETARCH:-$(dpkg --print-architecture)}"
export DEBIAN_FRONTEND=noninteractive

apt-get update
apt-get install -y --no-install-recommends \
  ca-certificates curl gnupg unzip \
  xvfb xauth openbox x11vnc xterm x11-utils \
  fonts-noto-core fonts-noto-cjk fonts-noto-color-emoji fonts-liberation

mkdir -p /usr/local/share/icaro
versions=/usr/local/share/icaro/browser-versions

case "${arch}" in
amd64)
  # Trust Google's key only if it is the one we expect.
  curl -fsSLo /tmp/google.pub https://dl.google.com/linux/linux_signing_key.pub
  gpg --batch --show-keys --with-colons /tmp/google.pub | awk -F: '$1 == "fpr" {print $10}' > /tmp/google.fpr
  if ! grep -qx "${GOOGLE_KEY_FINGERPRINT}" /tmp/google.fpr; then
    echo "Google's signing key does not have the expected fingerprint ${GOOGLE_KEY_FINGERPRINT}:" >&2
    cat /tmp/google.fpr >&2
    exit 1
  fi
  gpg --batch --dearmor -o /usr/share/keyrings/google-chrome.gpg /tmp/google.pub
  echo "deb [arch=amd64 signed-by=/usr/share/keyrings/google-chrome.gpg] https://dl.google.com/linux/chrome/deb/ stable main" \
    > /etc/apt/sources.list.d/google-chrome.list
  apt-get update
  if [ -n "${CHROME_VERSION}" ]; then
    apt-get install -y --no-install-recommends "google-chrome-stable=${CHROME_VERSION}"
  else
    apt-get install -y --no-install-recommends google-chrome-stable
  fi
  # The package adds a cron job and an apt source that re-imports the key;
  # updates come from rebuilding the image, never from inside a session.
  rm -f /etc/cron.daily/google-chrome /etc/default/google-chrome
  browser=/usr/bin/google-chrome
  ver="$("${browser}" --version | awk '{print $NF}')"
  curl -fsSLo /tmp/chromedriver.zip "https://storage.googleapis.com/chrome-for-testing-public/${ver}/linux64/chromedriver-linux64.zip"
  unzip -q /tmp/chromedriver.zip -d /tmp
  install -m 0755 /tmp/chromedriver-linux64/chromedriver /usr/local/bin/chromedriver
  echo "chromedriver-sha256 $(sha256sum /usr/local/bin/chromedriver | cut -d' ' -f1)" >> "${versions}"
  ;;
arm64)
  apt-get install -y --no-install-recommends chromium chromium-driver
  browser=/usr/bin/chromium
  ln -sf /usr/bin/chromium /usr/local/bin/google-chrome
  ;;
*)
  echo "unsupported architecture: ${arch}" >&2
  exit 1
  ;;
esac

# One name for the browser whatever the architecture.
ln -sf "${browser}" /usr/local/bin/icaro-browser
echo "browser $("${browser}" --version)" >> "${versions}"
echo "chromedriver $(chromedriver --version)" >> "${versions}"

# Playwright drives the installed Chrome over CDP; it downloads no browser.
PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm install -g --ignore-scripts \
  "playwright@${PLAYWRIGHT_VERSION}" "@playwright/mcp@${PLAYWRIGHT_MCP_VERSION}"
npm cache clean --force
echo "playwright ${PLAYWRIGHT_VERSION}" >> "${versions}"
echo "playwright-mcp ${PLAYWRIGHT_MCP_VERSION}" >> "${versions}"

apt-get purge -y --auto-remove gnupg
rm -rf /var/lib/apt/lists/* /tmp/google.pub /tmp/google.fpr /tmp/chromedriver.zip /tmp/chromedriver-linux64
cat "${versions}"
