#!/usr/bin/env sh
set -eu

WITH_BROWSER_COOKIES="${REELVAULT_WITH_BROWSER_COOKIES:-0}"
REF="${REELVAULT_REF:-main}"

while [ "$#" -gt 0 ]; do
    case "$1" in
        --with-browser-cookies)
            WITH_BROWSER_COOKIES=1
            shift
            ;;
        --ref)
            if [ "$#" -lt 2 ]; then
                echo "Error: --ref requires an argument." >&2
                exit 2
            fi
            REF="$2"
            shift 2
            ;;
        -h|--help)
            cat <<'EOF'
Install or upgrade ReelVault CLI.

Usage:
  sh install.sh [--with-browser-cookies] [--ref <branch-or-tag>]
EOF
            exit 0
            ;;
        *)
            echo "Unknown option: $1" >&2
            exit 2
            ;;
    esac
done

REPO_URL="https://github.com/Taki7980/reelvault.git"
ARCHIVE_URL="https://github.com/Taki7980/reelvault/archive/${REF}.tar.gz"
GIT_SPEC="git+${REPO_URL}@${REF}"

if [ "$WITH_BROWSER_COOKIES" = "1" ]; then
    UV_PIPX_SPEC="reelvault[browser-cookies] @ ${GIT_SPEC}"
    ARCHIVE_SPEC="reelvault[browser-cookies] @ ${ARCHIVE_URL}"
else
    UV_PIPX_SPEC="${GIT_SPEC}"
    ARCHIVE_SPEC="${ARCHIVE_URL}"
fi

step() {
    printf "==> %s\n" "$1"
}

find_python311() {
    for cand in python3.14 python3.13 python3.12 python3.11 python3 python; do
        if command -v "$cand" >/dev/null 2>&1; then
            if "$cand" -c 'import sys; raise SystemExit(0 if sys.version_info >= (3, 11) else 1)' >/dev/null 2>&1; then
                printf "%s" "$cand"
                return 0
            fi
        fi
    done
    return 1
}

ORIG_PATH="${PATH:-}"
if command -v git >/dev/null 2>&1; then
    INSTALL_SPEC="$UV_PIPX_SPEC"
else
    INSTALL_SPEC="$ARCHIVE_SPEC"
fi

INSTALL_METHOD=""

if command -v uv >/dev/null 2>&1; then
    step "Installing ReelVault via uv (${REF})..."
    uv tool install --upgrade --force --python ">=3.11" "$INSTALL_SPEC"
    if ! command -v reelvault >/dev/null 2>&1; then
        uv tool update-shell >/dev/null 2>&1 || true
    fi
    INSTALL_METHOD="uv tool"
elif command -v pipx >/dev/null 2>&1; then
    step "Installing ReelVault via pipx (${REF})..."
    pipx install --force "$INSTALL_SPEC"
    if ! command -v reelvault >/dev/null 2>&1; then
        pipx ensurepath >/dev/null 2>&1 || true
    fi
    INSTALL_METHOD="pipx"
else
    PY_BIN="$(find_python311 || true)"
    if [ -z "$PY_BIN" ]; then
        echo "Error: Python 3.11+ is required and was not found on PATH." >&2
        echo "Install uv (automatically provisions Python):" >&2
        echo "  curl -LsSf https://astral.sh/uv/install.sh | sh" >&2
        echo "Or install Python 3.12+ (e.g. brew install python@3.12 / apt install python3)." >&2
        exit 1
    fi

    VENV_DIR="${HOME}/.reelvault/.venv"
    VENV_PY="${VENV_DIR}/bin/python"
    BIN_DIR="${HOME}/.local/bin"
    WRAPPER="${BIN_DIR}/reelvault"

    if [ ! -x "$VENV_PY" ]; then
        step "Creating isolated environment at ${VENV_DIR}..."
        "$PY_BIN" -m venv "$VENV_DIR"
    fi

    step "Installing ReelVault into ${VENV_DIR}..."
    "$VENV_PY" -m pip install --upgrade pip --quiet
    "$VENV_PY" -m pip install --upgrade --force-reinstall "$INSTALL_SPEC"

    mkdir -p "$BIN_DIR"
    cat > "$WRAPPER" <<'EOF'
#!/usr/bin/env sh
if [ -x "$HOME/.reelvault/.venv/bin/reelvault" ]; then
    exec "$HOME/.reelvault/.venv/bin/reelvault" "$@"
fi
exec "$HOME/.reelvault/.venv/bin/python" -m reelvault "$@"
EOF
    chmod 0755 "$WRAPPER"
    PATH="${BIN_DIR}:${PATH}"
    export PATH
    INSTALL_METHOD="$VENV_DIR"
fi

echo ""
step "Running self-check (reelvault --doctor)..."
if command -v reelvault >/dev/null 2>&1; then
    reelvault --doctor || true
elif [ -x "${HOME}/.local/bin/reelvault" ]; then
    "${HOME}/.local/bin/reelvault" --doctor || true
fi

echo ""
echo "ReelVault installed via ${INSTALL_METHOD}."
case ":${ORIG_PATH}:" in
    *":${HOME}/.local/bin:"*) ;;
    *)
        if ! command -v reelvault >/dev/null 2>&1 || [ "$INSTALL_METHOD" = "${HOME}/.reelvault/.venv" ]; then
            echo "Add ${HOME}/.local/bin to your PATH if 'reelvault' is not found:"
            echo '  export PATH="$HOME/.local/bin:$PATH"'
        fi
        ;;
esac
echo "Run: reelvault --help"
