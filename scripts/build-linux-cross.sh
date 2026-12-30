#!/usr/bin/env bash
# =============================================================================
# scripts/build-linux-cross.sh
#
# 在 macOS 上本地交叉编译 Linux 版 yagent（x86_64 + aarch64），并与 codeseek
# 联合编译。默认只构建 x86_64，可用 -a aarch64 / -a all 指定其它架构。产出：
#   dist/release/yagent-linux-x86_64   (GOARCH=amd64)
#   dist/release/yagent-linux-aarch64  (GOARCH=arm64)
# 二者都是静态链接的 ELF，内嵌该平台的 codeseek / fzf / rg / browser-control /
# plasma.pyz / ptc_runner.py / 占位文件 1。
#
# -----------------------------------------------------------------------------
# 为什么走 zig 路线（cargo-zigbuild）
# -----------------------------------------------------------------------------
# codeseek 依赖大量 C/C++ 代码（rusqlite 的 bundled sqlite、tree-sitter 各语法、
# openssl-src 等），交叉编译必须有一个「面向目标平台」的 C 交叉编译器；而 macOS
# 上默认没有 Linux 的 gcc / musl-gcc 工具链。zig 自带 C 编译器以及 musl / glibc
# 的交叉编译 sysroot（zig cc），cargo-zigbuild 只是把 cargo 的 linker / CC 映射
# 到 zig cc，于是不用 Docker、不用一整条 Linux 工具链就能在 macOS 上产出
# *-unknown-linux-musl 的静态二进制。Rust 侧只需要 rustup target add 对应的
# musl target（x86_64-unknown-linux-musl / aarch64-unknown-linux-musl）。
#
# -----------------------------------------------------------------------------
# 为什么每个平台构建前必须「换出」dist/bin
# -----------------------------------------------------------------------------
# 根 embed.go 用 `//go:embed dist/bin/*` 整目录嵌入，不按平台过滤：构建那一刻
# dist/bin 里有什么文件，就会被原封不动嵌进 yagent。而宿主机的 dist/bin 平时
# 混着 macOS 版的 codeseek / fzf / browser-control，甚至手工留下的
# yagent-profile（上百 MB）。如果不换，就会把这些宿主二进制整份嵌进 Linux 产物
# （体积暴涨且毫无用处）。因此本脚本为每个平台准备一份干净的 staging
# （dist/.cross-staging/<arch>/bin），构建该平台前把宿主 dist/bin 挪到
# dist/.bin.host-backup、把 staging 拷进 dist/bin，构建完立刻还原；trap 保证
# 失败/中断时也会还原，脚本开头也会先恢复上次中断遗留的备份。
#
# -----------------------------------------------------------------------------
# aarch64 的 rg 为什么用 gnu 版
# -----------------------------------------------------------------------------
# 上游 BurntSushi/ripgrep 15.1.0 没有 aarch64-unknown-linux-musl 的资产，只有
# aarch64-unknown-linux-gnu，所以 aarch64 一律回落 gnu 版（见 arch_rg_url）。
# 这只影响 rg 这个第三方工具，不影响 yagent / codeseek 本身（它们是 musl 静态的）。
#
# -----------------------------------------------------------------------------
# 为什么打 patches/codeseek-vendored-openssl.patch
# -----------------------------------------------------------------------------
# codeseek 的 reqwest → native-tls → openssl-sys 在 Linux 目标上需要链接 libssl。
# 在 macOS 上交叉编译时没有目标平台的 libssl，因此给 Cargo.toml 追加
# openssl-sys / openssl 的 `features = ["vendored"]`，让 openssl-src 用 zig cc
# 从源码静态编译一份 OpenSSL。patch 只在本次交叉编译期间生效：脚本退出时
# （无论成功失败）都会用 git checkout 还原 codeseek 的 Cargo.toml / Cargo.lock，
# 保证不污染子模块工作树；如果 Cargo.toml 里已经有 openssl-sys（说明 patch
# 本来就打好了），脚本不会改动也不会还原它。
#
# -----------------------------------------------------------------------------
# 用法与依赖
# -----------------------------------------------------------------------------
# 依赖：go、cargo + rustup、zig、cargo-zigbuild、对应 rustup target；
#       protoc 可选（缺失只警告）。缺依赖时脚本会打印所需安装命令，
#       加 --install-deps 可自动安装可自动处理的部分。详见 --help。
# 环境变量：JOBS / CODESEEK_LTO / DEBUG / FORCE_COLOR（见 --help）
# 兼容性：必须兼容 macOS 自带 bash 3.2（不使用关联数组 / mapfile 等 bash 4 特性）。
# =============================================================================

set -euo pipefail

# =============================================================================
# 路径常量
# =============================================================================
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
CODESEEK_DIR="$ROOT/codeseek/rust-core"
CODESEEK_REPO="$ROOT/codeseek"
EMBED_BIN="$ROOT/dist/bin"
STAGE_ROOT="$ROOT/dist/.cross-staging"
CACHE_DIR="$ROOT/dist/.cross-cache"
OUT_DIR="$ROOT/dist/release"
HOST_BIN_BACKUP="$ROOT/dist/.bin.host-backup"
PATCH_FILE="$ROOT/patches/codeseek-vendored-openssl.patch"
SCRIPT_NAME="$(basename "$0")"

# 第三方发行版资产版本（与 .github/workflows/release.yml 保持一致）
FZF_VERSION="0.73.1"
RIPGREP_VERSION="15.1.0"
BROWSER_CONTROL_VERSION="0.1.1"

# 产物大小 sanity 阈值（30MB）：低于它大概率是 codeseek 没被嵌进去
MIN_EXPECTED_BYTES=$((30 * 1024 * 1024))

# =============================================================================
# 颜色（非 tty 时为空串；bash 3.2 支持 $'...' ANSI-C 引号）
# =============================================================================
if [[ -t 1 ]] || [[ "${FORCE_COLOR:-}" == "1" ]]; then
    RED=$'\033[0;31m'
    GREEN=$'\033[0;32m'
    YELLOW=$'\033[1;33m'
    CYAN=$'\033[0;36m'
    MAGENTA=$'\033[0;35m'
    BOLD=$'\033[1m'
    DIM=$'\033[2m'
    RESET=$'\033[0m'
else
    RED=''
    GREEN=''
    YELLOW=''
    CYAN=''
    MAGENTA=''
    BOLD=''
    DIM=''
    RESET=''
fi

# =============================================================================
# 全局状态
# =============================================================================
ARCH_ARG="x86_64"
ARCH_LIST=()
INSTALL_DEPS=0
SKIP_CODESEEK=0
FORCE_DOWNLOAD=0
CLEAN_ONLY=0
PATCH_APPLIED=0
CLEANUP_DONE=0
DOWNLOADED_FILE=""

# =============================================================================
# 日志
# =============================================================================
_ts() {
    date -u +"%H:%M:%S"
}

log_info() {
    printf '%s[%s]%s %sINFO%s  %s\n' "$DIM" "$(_ts)" "$RESET" "$CYAN" "$RESET" "$*"
}

log_ok() {
    printf '%s[%s]%s %sOK%s    %s\n' "$DIM" "$(_ts)" "$RESET" "$GREEN" "$RESET" "$*"
}

log_warn() {
    printf '%s[%s]%s %sWARN%s  %s\n' "$DIM" "$(_ts)" "$RESET" "$YELLOW" "$RESET" "$*" >&2
}

log_error() {
    printf '%s[%s]%s %sERROR%s %s\n' "$DIM" "$(_ts)" "$RESET" "$RED" "$RESET" "$*" >&2
}

log_debug() {
    if [[ "${DEBUG:-0}" == "1" ]]; then
        printf '%s[%s]%s %sDEBUG%s %s\n' "$DIM" "$(_ts)" "$RESET" "$MAGENTA" "$RESET" "$*" >&2
    fi
}

# 阶段标题
stage() {
    printf '\n%s======================================================================%s\n' "$BOLD" "$RESET"
    printf '%s>> %s%s\n' "$BOLD" "$*" "$RESET"
    printf '%s======================================================================%s\n' "$BOLD" "$RESET"
}

command_exists() {
    command -v "$1" >/dev/null 2>&1
}

# =============================================================================
# 架构相关映射（bash 3.2 没有关联数组，用 case 函数代替）
# =============================================================================

# arch -> rust target triple
arch_rust_triple() {
    case "$1" in
        x86_64)  printf '%s\n' "x86_64-unknown-linux-musl" ;;
        aarch64) printf '%s\n' "aarch64-unknown-linux-musl" ;;
        *) return 1 ;;
    esac
}

# arch -> go GOARCH
arch_goarch() {
    case "$1" in
        x86_64)  printf '%s\n' "amd64" ;;
        aarch64) printf '%s\n' "arm64" ;;
        *) return 1 ;;
    esac
}

# arch -> 最终产物文件名
arch_artifact_name() {
    case "$1" in
        x86_64)  printf '%s\n' "yagent-linux-x86_64" ;;
        aarch64) printf '%s\n' "yagent-linux-aarch64" ;;
        *) return 1 ;;
    esac
}

# arch -> `file` 输出里应包含的机器字段
arch_file_machine() {
    case "$1" in
        x86_64)  printf '%s\n' "x86-64" ;;
        aarch64) printf '%s\n' "ARM aarch64" ;;
        *) return 1 ;;
    esac
}

arch_fzf_url() {
    case "$1" in
        x86_64)
            printf 'https://github.com/junegunn/fzf/releases/download/v%s/fzf-%s-linux_amd64.tar.gz\n' \
                "$FZF_VERSION" "$FZF_VERSION" ;;
        aarch64)
            printf 'https://github.com/junegunn/fzf/releases/download/v%s/fzf-%s-linux_arm64.tar.gz\n' \
                "$FZF_VERSION" "$FZF_VERSION" ;;
        *) return 1 ;;
    esac
}

# 注意：aarch64 回落 gnu 版 —— 上游 ripgrep 没有 aarch64-unknown-linux-musl 资产
arch_rg_url() {
    case "$1" in
        x86_64)
            printf 'https://github.com/BurntSushi/ripgrep/releases/download/%s/ripgrep-%s-x86_64-unknown-linux-musl.tar.gz\n' \
                "$RIPGREP_VERSION" "$RIPGREP_VERSION" ;;
        aarch64)
            printf 'https://github.com/BurntSushi/ripgrep/releases/download/%s/ripgrep-%s-aarch64-unknown-linux-gnu.tar.gz\n' \
                "$RIPGREP_VERSION" "$RIPGREP_VERSION" ;;
        *) return 1 ;;
    esac
}

arch_bc_url() {
    case "$1" in
        x86_64)
            printf 'https://github.com/keon/browser-control/releases/download/v%s/browser-control-x86_64-unknown-linux-gnu.tar.gz\n' \
                "$BROWSER_CONTROL_VERSION" ;;
        aarch64)
            printf 'https://github.com/keon/browser-control/releases/download/v%s/browser-control-aarch64-unknown-linux-gnu.tar.gz\n' \
                "$BROWSER_CONTROL_VERSION" ;;
        *) return 1 ;;
    esac
}

# =============================================================================
# 依赖检查 / 自动安装
# =============================================================================

# 执行一条安装命令；失败返回 1
run_install() {
    local label="$1"
    shift
    log_info "安装 ${label}: $*"
    if ! "$@"; then
        log_error "安装 ${label} 失败（命令: $*）"
        return 1
    fi
    log_ok "${label} 安装完成"
}

cargo_zigbuild_available() {
    if command_exists cargo-zigbuild; then
        return 0
    fi
    if command_exists cargo && cargo zigbuild --help >/dev/null 2>&1; then
        return 0
    fi
    return 1
}

rust_target_installed() {
    local triple="$1"
    local t
    while IFS= read -r t; do
        if [[ "$t" == "$triple" ]]; then
            return 0
        fi
    done <<< "$(rustup target list --installed 2>/dev/null || true)"
    return 1
}

# 检查某个 arch 所需依赖。
# 带 --install-deps 时自动安装可自动处理的部分；
# 否则打印需要执行的安装命令并返回 1。
preflight_arch() {
    local arch="$1"
    local triple
    triple="$(arch_rust_triple "$arch")"
    local missing=0
    local hints=""
    local need_rust=1
    if [[ "$SKIP_CODESEEK" == "1" ]]; then
        need_rust=0
    fi

    # ---- Go（始终需要；不在自动安装列表，缺失时只给提示命令）----
    if command_exists go; then
        log_debug "go: $(command -v go)"
    else
        missing=1
        hints="${hints}"$'\n'"  brew install go          # 或按 https://go.dev/doc/install 安装"
    fi

    if [[ "$need_rust" == "1" ]]; then
        # ---- cargo + rustup ----
        if command_exists cargo && command_exists rustup; then
            log_debug "cargo: $(command -v cargo)"
        else
            missing=1
            hints="${hints}"$'\n'"  curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh   # 安装 rustup + cargo"
        fi

        # ---- zig（zig cc 作为 C 交叉编译器）----
        if command_exists zig; then
            log_debug "zig: $(command -v zig)"
        elif [[ "$INSTALL_DEPS" == "1" ]]; then
            if command_exists brew; then
                run_install "zig" brew install zig || return 1
            else
                log_error "缺少 brew，无法自动安装 zig（请先安装 Homebrew: https://brew.sh）"
                return 1
            fi
        else
            missing=1
            hints="${hints}"$'\n'"  brew install zig"
        fi

        # ---- cargo-zigbuild ----
        if cargo_zigbuild_available; then
            log_debug "cargo-zigbuild: ok"
        elif [[ "$INSTALL_DEPS" == "1" ]]; then
            run_install "cargo-zigbuild" cargo install cargo-zigbuild --locked || return 1
        else
            missing=1
            hints="${hints}"$'\n'"  cargo install cargo-zigbuild --locked"
        fi

        # ---- rustup target ----
        if command_exists rustup; then
            if rust_target_installed "$triple"; then
                log_debug "rustup target: ${triple}"
            elif [[ "$INSTALL_DEPS" == "1" ]]; then
                run_install "rust target ${triple}" rustup target add "$triple" || return 1
            else
                missing=1
                hints="${hints}"$'\n'"  rustup target add ${triple}"
            fi
        fi
    fi

    # ---- protoc（可选依赖：缺失只 warn，不 fail）----
    if ! command_exists protoc; then
        if [[ "$INSTALL_DEPS" == "1" ]] && command_exists brew; then
            log_warn "未找到 protoc（可选依赖），尝试 brew install protobuf"
            run_install "protobuf" brew install protobuf || log_warn "protobuf 安装失败（不影响构建）"
        else
            log_warn "未找到 protoc（可选依赖，不阻塞构建）；如需安装: brew install protobuf"
        fi
    fi

    if [[ "$missing" == "1" ]]; then
        if [[ "$INSTALL_DEPS" == "1" ]]; then
            log_error "以下依赖无法自动安装，请手动处理后重试（${arch}）："
        else
            log_error "缺少构建依赖（${arch}）。请执行以下命令后重试（或加 --install-deps 自动安装可自动处理的部分）："
        fi
        printf '%s%s%s\n' "$YELLOW" "$hints" "$RESET" >&2
        return 1
    fi
    return 0
}

# =============================================================================
# vendored-openssl patch（只打一次；退出时由 trap 还原）
# =============================================================================
apply_openssl_patch() {
    if grep -q 'openssl-sys' "$CODESEEK_DIR/Cargo.toml" 2>/dev/null; then
        log_info "vendored-openssl patch 已在位（Cargo.toml 已含 openssl-sys），本脚本不改动也不还原它"
        PATCH_APPLIED=0
        return 0
    fi
    if [[ ! -f "$PATCH_FILE" ]]; then
        log_error "找不到 patch 文件: $PATCH_FILE"
        return 1
    fi
    if [[ ! -e "$CODESEEK_REPO/.git" ]]; then
        log_error "codeseek 不是 git 仓库（submodule 未初始化？），无法 apply / 还原 patch"
        return 1
    fi
    log_info "应用 patches/codeseek-vendored-openssl.patch（只在本次交叉编译期间生效）..."
    if ! ( cd "$CODESEEK_REPO" && git apply --verbose ../patches/codeseek-vendored-openssl.patch ); then
        log_error "git apply 失败: $PATCH_FILE"
        return 1
    fi
    PATCH_APPLIED=1
    log_ok "vendored-openssl patch 已应用（退出时自动还原）"
}

revert_openssl_patch() {
    if [[ "$PATCH_APPLIED" != "1" ]]; then
        return 0
    fi
    PATCH_APPLIED=0
    log_info "还原 codeseek/rust-core/Cargo.toml 与 Cargo.lock（撤销 vendored-openssl patch）..."
    if git -C "$CODESEEK_REPO" checkout -- rust-core/Cargo.toml rust-core/Cargo.lock; then
        log_ok "codeseek 工作树已还原"
    else
        log_warn "还原 Cargo.toml / Cargo.lock 失败，请手动检查: git -C codeseek status"
    fi
}

# =============================================================================
# dist/bin 换出 / 还原
# =============================================================================
restore_host_dist_bin() {
    if [[ ! -e "$HOST_BIN_BACKUP" ]]; then
        return 0
    fi
    log_info "还原宿主 dist/bin（${HOST_BIN_BACKUP} -> ${EMBED_BIN}）"
    rm -rf "$EMBED_BIN"
    mv "$HOST_BIN_BACKUP" "$EMBED_BIN"
    log_ok "宿主 dist/bin 已还原"
}

# 脚本开头调用：恢复上次中断遗留的备份
recover_leftover_backup() {
    if [[ -e "$HOST_BIN_BACKUP" ]]; then
        log_warn "发现上次中断遗留的 dist/bin 备份: ${HOST_BIN_BACKUP}"
        restore_host_dist_bin
    fi
}

# 把宿主 dist/bin 挪到备份处，再把该 arch 的 staging 拷进 dist/bin
swap_in_stage_bin() {
    local arch="$1"
    local stage_bin="$STAGE_ROOT/$arch/bin"
    if [[ ! -d "$stage_bin" ]]; then
        log_error "staging 目录不存在: $stage_bin"
        return 1
    fi
    if [[ -e "$HOST_BIN_BACKUP" ]]; then
        log_error "备份目录已存在，拒绝继续: $HOST_BIN_BACKUP"
        return 1
    fi
    log_info "换出宿主 dist/bin -> ${HOST_BIN_BACKUP}"
    if [[ -e "$EMBED_BIN" ]]; then
        mv "$EMBED_BIN" "$HOST_BIN_BACKUP"
    else
        # 全新 checkout 时 dist/bin 可能还不存在：建空目录占位，退出时还原为空目录
        mkdir -p "$HOST_BIN_BACKUP"
    fi
    mkdir -p "$EMBED_BIN"
    cp -R "$stage_bin/." "$EMBED_BIN/"
    log_ok "已换入 ${arch} 的嵌入二进制: $(ls -A "$EMBED_BIN" | tr '\n' ' ')"
}

# =============================================================================
# 统一清理（trap）：还原 dist/bin 与 codeseek patch，并保持退出码
# =============================================================================
cleanup() {
    local rc=$?
    if [[ "$CLEANUP_DONE" == "1" ]]; then
        return 0
    fi
    CLEANUP_DONE=1
    trap - EXIT INT TERM
    restore_host_dist_bin || true
    revert_openssl_patch || true
    exit "$rc"
}

# =============================================================================
# 第三方二进制下载与解包
# =============================================================================

# 下载到缓存；结果路径写入全局 DOWNLOADED_FILE（函数里不往 stdout 打日志之外的杂讯）
download_to_cache() {
    local url="$1"
    local fname
    fname="$(basename "$url")"
    local dest="$CACHE_DIR/$fname"
    DOWNLOADED_FILE="$dest"
    mkdir -p "$CACHE_DIR"
    if [[ -f "$dest" && "$FORCE_DOWNLOAD" != "1" ]]; then
        log_info "使用缓存 $(basename "$dest")"
        return 0
    fi
    log_info "下载 $(basename "$dest") <- $url"
    local tmp="${dest}.part"
    rm -f "$tmp"
    if command_exists curl; then
        if ! curl -fL --retry 3 --retry-delay 2 -o "$tmp" "$url"; then
            rm -f "$tmp"
            log_error "下载失败: $url"
            return 1
        fi
    elif command_exists wget; then
        if ! wget -O "$tmp" "$url"; then
            rm -f "$tmp"
            log_error "下载失败: $url"
            return 1
        fi
    else
        log_error "需要 curl 或 wget 才能下载第三方二进制"
        return 1
    fi
    mv "$tmp" "$dest"
    log_ok "下载完成: $(basename "$dest")"
}

# 从 tar.gz 里解出指定名字的文件（上游 tar 包有的带目录前缀，统一用 find 定位）
extract_bin_from_tar() {
    local archive="$1"
    local want="$2"
    local dest="$3"
    mkdir -p "$STAGE_ROOT"
    local tmpdir
    tmpdir="$(mktemp -d "$STAGE_ROOT/.extract.XXXXXX")"
    if ! tar -xzf "$archive" -C "$tmpdir"; then
        rm -rf "$tmpdir"
        log_error "解压失败: $archive"
        return 1
    fi
    local found
    found="$(find "$tmpdir" -type f -name "$want" -print -quit)"
    if [[ -z "$found" ]]; then
        rm -rf "$tmpdir"
        log_error "压缩包中找不到 ${want}: $archive"
        return 1
    fi
    mkdir -p "$(dirname "$dest")"
    cp "$found" "$dest"
    chmod +x "$dest"
    rm -rf "$tmpdir"
    log_ok "解出 $(basename "$dest")（来自 $(basename "$archive")）"
}

# =============================================================================
# 各阶段：staging 组装、codeseek 交叉编译、Go 构建、验证
# =============================================================================

# 组装某 arch 的 dist/bin staging：
#   codeseek + fzf + rg + browser-control + plasma.pyz + ptc_runner.py + 0 字节占位文件 1
stage_arch_bin() {
    local arch="$1"
    local triple
    triple="$(arch_rust_triple "$arch")"
    local stage_bin="$STAGE_ROOT/$arch/bin"

    stage "组装 ${arch} 的 dist/bin staging"

    rm -rf "$STAGE_ROOT/$arch"
    mkdir -p "$stage_bin"

    # 1) codeseek（该 arch 的 Rust 交叉编译产物）
    local codeseek_src="$CODESEEK_DIR/target/$triple/release/codeseek"
    if [[ ! -f "$codeseek_src" ]]; then
        log_error "找不到 codeseek 产物: $codeseek_src"
        return 1
    fi
    cp "$codeseek_src" "$stage_bin/codeseek"
    chmod +x "$stage_bin/codeseek"
    log_ok "codeseek <- $codeseek_src"

    # 2) fzf
    download_to_cache "$(arch_fzf_url "$arch")" || return 1
    extract_bin_from_tar "$DOWNLOADED_FILE" "fzf" "$stage_bin/fzf" || return 1

    # 3) rg（aarch64 用 gnu 版，原因见文件头注释）
    download_to_cache "$(arch_rg_url "$arch")" || return 1
    extract_bin_from_tar "$DOWNLOADED_FILE" "rg" "$stage_bin/rg" || return 1

    # 4) browser-control
    download_to_cache "$(arch_bc_url "$arch")" || return 1
    extract_bin_from_tar "$DOWNLOADED_FILE" "browser-control" "$stage_bin/browser-control" || return 1

    # 5) plasma.pyz（平台无关的 python zipapp）；工作树没有时从 git HEAD 兜底
    if [[ -f "$EMBED_BIN/plasma.pyz" ]]; then
        cp "$EMBED_BIN/plasma.pyz" "$stage_bin/plasma.pyz"
    else
        log_warn "dist/bin/plasma.pyz 不存在，从 git HEAD 兜底取出"
        if ! git -C "$ROOT" show HEAD:dist/bin/plasma.pyz > "$stage_bin/plasma.pyz" 2>/dev/null || [[ ! -s "$stage_bin/plasma.pyz" ]]; then
            log_error "无法取得 dist/bin/plasma.pyz（工作树与 git HEAD 都没有）"
            return 1
        fi
    fi
    chmod +x "$stage_bin/plasma.pyz"

    # 6) ptc_runner.py（平台无关的 Python 执行器，宿主侧 internal/ptc 按需 spawn 它）；
    #    工作树没有时同样从 git HEAD 兜底。dist/ 被 .gitignore 忽略，这文件靠强制入库才能
    #    被 git show 取到，与 plasma.pyz 同理。
    if [[ -f "$EMBED_BIN/ptc_runner.py" ]]; then
        cp "$EMBED_BIN/ptc_runner.py" "$stage_bin/ptc_runner.py"
    else
        log_warn "dist/bin/ptc_runner.py 不存在，从 git HEAD 兜底取出"
        if ! git -C "$ROOT" show HEAD:dist/bin/ptc_runner.py > "$stage_bin/ptc_runner.py" 2>/dev/null || [[ ! -s "$stage_bin/ptc_runner.py" ]]; then
            log_error "无法取得 dist/bin/ptc_runner.py（工作树与 git HEAD 都没有）"
            return 1
        fi
    fi
    chmod +x "$stage_bin/ptc_runner.py"

    # 7) go:embed 占位文件 1（0 字节，保证 dist/bin 永不为空）
    : > "$stage_bin/1"

    log_ok "staging 就绪: $stage_bin"
    log_debug "staging 内容: $(ls -A "$stage_bin" | tr '\n' ' ')"
}

# cargo zigbuild 交叉编译 codeseek
build_codeseek_arch() {
    local arch="$1"
    local triple
    triple="$(arch_rust_triple "$arch")"
    local bin="$CODESEEK_DIR/target/$triple/release/codeseek"

    stage "交叉编译 codeseek (${triple})"

    if [[ -n "${CODESEEK_LTO:-}" ]]; then
        log_info "CODESEEK_LTO=${CODESEEK_LTO}（CARGO_PROFILE_RELEASE_LTO=${CARGO_PROFILE_RELEASE_LTO:-}）"
    fi

    local -a cargo_args
    cargo_args=(zigbuild --release --target "$triple" --manifest-path "$CODESEEK_DIR/Cargo.toml")
    if [[ -n "${JOBS:-}" ]]; then
        cargo_args+=(-j "$JOBS")
    fi

    log_info "OPENSSL_STATIC=1 PKG_CONFIG_ALLOW_CROSS=1 cargo ${cargo_args[*]}"
    log_info "（首次会从源码交叉编译 openssl / sqlite / tree-sitter 等 C 依赖，耗时较长）"

    local start_time
    start_time="$(date +%s)"
    if ! ( cd "$CODESEEK_DIR" && OPENSSL_STATIC=1 PKG_CONFIG_ALLOW_CROSS=1 cargo "${cargo_args[@]}" ); then
        log_error "cargo zigbuild 失败 (${triple})"
        return 1
    fi
    if [[ ! -f "$bin" ]]; then
        log_error "cargo zigbuild 结束但找不到产物: $bin"
        return 1
    fi
    log_ok "codeseek 交叉编译完成 ($(( $(date +%s) - start_time ))s) -> $bin"
}

# Go 交叉构建（沿用 CI 的 ldflags 形式，另加 -trimpath）
build_go_binary() {
    local arch="$1"
    local goarch out_name out_path
    goarch="$(arch_goarch "$arch")"
    out_name="$(arch_artifact_name "$arch")"
    out_path="$OUT_DIR/$out_name"

    stage "Go 构建 yagent (${out_name})"

    mkdir -p "$OUT_DIR"

    local version build_time git_commit ldflags
    version="$(git -C "$ROOT" describe --tags --exact-match 2>/dev/null || git -C "$ROOT" describe --tags --abbrev=0 2>/dev/null || printf 'dev\n')"
    build_time="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    git_commit="$(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || printf 'unknown\n')"

    ldflags="-s -w -X 'yagent/internal/globalctx.Version=${version}' -X 'yagent/internal/globalctx.BuildTime=${build_time}' -X 'yagent/internal/globalctx.GitCommit=${git_commit}'"
    log_info "version=${version} commit=${git_commit} build_time=${build_time}"
    log_info "GOOS=linux GOARCH=${goarch} CGO_ENABLED=0 go build -trimpath -o ${out_path} ."

    local start_time
    start_time="$(date +%s)"
    if ! ( cd "$ROOT" && GOOS=linux GOARCH="$goarch" CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "$out_path" . ); then
        log_error "go build 失败 (${arch})"
        return 1
    fi
    log_ok "go build 完成 ($(( $(date +%s) - start_time ))s) -> $out_path"
}

# 验证产物：ELF 64-bit LSB + 架构断言 + 大小 sanity
verify_artifact() {
    local arch="$1"
    local path="$2"

    stage "验证产物 ${arch}"

    if [[ ! -f "$path" ]]; then
        log_error "产物不存在: $path"
        return 1
    fi

    local desc
    desc="$(file "$path")"
    log_info "file: ${desc}"

    case "$desc" in
        *"ELF 64-bit LSB"*) ;;
        *)
            log_error "断言失败：file 输出未包含 'ELF 64-bit LSB'"
            return 1
            ;;
    esac

    local machine
    machine="$(arch_file_machine "$arch")"
    case "$desc" in
        *"$machine"*) ;;
        *)
            log_error "断言失败：file 输出未包含 '${machine}'"
            return 1
            ;;
    esac
    log_ok "ELF 架构断言通过：${machine}"

    ls -lh "$path"

    local size_bytes size_mb
    size_bytes="$(wc -c < "$path" | tr -d ' ')"
    size_mb="$(awk -v b="$size_bytes" 'BEGIN { printf "%.1f", b / 1048576 }')"
    if [[ "$size_bytes" -lt "$MIN_EXPECTED_BYTES" ]]; then
        log_warn "产物大小 ${size_mb}MB < 30MB：很可能 codeseek 没嵌进去（检查 dist/bin 换出是否成功）"
    else
        log_ok "产物大小 ${size_mb}MB"
    fi
    return 0
}

# =============================================================================
# 清理 / 汇总 / 帮助
# =============================================================================
do_clean() {
    stage "清理交叉构建缓存"

    rm -rf "$STAGE_ROOT" "$CACHE_DIR"
    log_info "已删除: $STAGE_ROOT"
    log_info "已删除: $CACHE_DIR"

    local a triple
    for a in x86_64 aarch64; do
        triple="$(arch_rust_triple "$a")"
        rm -rf "$CODESEEK_DIR/target/$triple"
        log_info "已删除: $CODESEEK_DIR/target/$triple"
    done

    log_ok "清理完成"
}

print_summary() {
    stage "构建产物"

    local a name path size_bytes size_mb
    for a in ${ARCH_LIST[@]+"${ARCH_LIST[@]}"}; do
        name="$(arch_artifact_name "$a")"
        path="$OUT_DIR/$name"
        if [[ -f "$path" ]]; then
            size_bytes="$(wc -c < "$path" | tr -d ' ')"
            size_mb="$(awk -v b="$size_bytes" 'BEGIN { printf "%.1f", b / 1048576 }')"
            printf '  %s%-24s%s %s（%s MB，%s bytes）\n' "$GREEN" "$name" "$RESET" "$path" "$size_mb" "$size_bytes"
        else
            printf '  %s%-24s%s 缺失\n' "$YELLOW" "$name" "$RESET"
        fi
    done

    printf '\n%s下一步如何验证:%s\n' "$BOLD" "$RESET"
    printf '  1) 本机确认是 Linux ELF:\n'
    printf '       file %s/yagent-linux-x86_64 %s/yagent-linux-aarch64\n' "$OUT_DIR" "$OUT_DIR"
    printf '  2) 拷到对应 Linux 机器直接运行:\n'
    printf '       ./yagent-linux-x86_64 --version\n'
    printf '       ./yagent-linux-aarch64 --version\n'
    printf '  3) 没有 Linux 机器时用 Docker 验证（Apple Silicon 上 x86_64 走仿真）:\n'
    printf '       docker run --rm --platform linux/amd64 -v "%s:/out" debian:stable /out/yagent-linux-x86_64 --version\n' "$OUT_DIR"
    printf '       docker run --rm --platform linux/arm64 -v "%s:/out" debian:stable /out/yagent-linux-aarch64 --version\n' "$OUT_DIR"
    printf '  4) 运行后确认 codeseek / rg / fzf 等内嵌能力正常。\n'
}

show_help() {
    cat <<EOF
${BOLD}${SCRIPT_NAME}${RESET} —— 在 macOS 本地交叉编译 Linux 版 yagent（x86_64 / aarch64，联合编译 codeseek）

${BOLD}用法:${RESET}
  ${SCRIPT_NAME} [选项]

${BOLD}选项:${RESET}
  -a, --arch <ARCH>     目标架构：x86_64 | aarch64 | all（默认: x86_64）
  --install-deps        缺依赖时自动安装：
                          brew install zig / brew install protobuf
                          cargo install cargo-zigbuild --locked
                          rustup target add <triple>
  --skip-codeseek       跳过 codeseek 的 Rust 交叉编译，直接复用
                        codeseek/rust-core/target/<triple>/release/codeseek（不存在则报错）
  --force-download      忽略 dist/.cross-cache 缓存，重新下载 fzf / rg / browser-control
  --clean               清理 dist/.cross-staging、dist/.cross-cache 以及
                        codeseek/rust-core/target/<triple> 后退出
  -h, --help            显示本帮助

${BOLD}环境变量:${RESET}
  JOBS                  透传给 cargo 的并行度（cargo ... -j \$JOBS）
  CODESEEK_LTO          若设置则 export CARGO_PROFILE_RELEASE_LTO=\$CODESEEK_LTO
                        （例如 thin 可大幅缩短 fat LTO 的链接时间）
  DEBUG=1               打印调试日志
  FORCE_COLOR=1         非 tty 时也强制彩色输出

${BOLD}产物:${RESET}
  dist/release/yagent-linux-x86_64    GOARCH=amd64, rust x86_64-unknown-linux-musl
  dist/release/yagent-linux-aarch64   GOARCH=arm64, rust aarch64-unknown-linux-musl

${BOLD}依赖:${RESET}
  必需: go、cargo + rustup、zig、cargo-zigbuild、对应 rustup target
  可选: protoc（缺失只警告，不阻塞构建）
  缺依赖时脚本会打印所需安装命令；加 --install-deps 可自动安装可自动处理的部分。

${BOLD}示例:${RESET}
  ${SCRIPT_NAME}                           # 默认只构建 x86_64
  ${SCRIPT_NAME} -a all                     # 同时构建 x86_64 与 aarch64
  ${SCRIPT_NAME} -a aarch64                 # 只构建 aarch64
  ${SCRIPT_NAME} --install-deps             # 自动补齐 zig / cargo-zigbuild / rust target
  JOBS=8 CODESEEK_LTO=thin ${SCRIPT_NAME}   # 限制并行度 + 改用 thin LTO
  ${SCRIPT_NAME} --skip-codeseek -a x86_64  # 复用已有 codeseek，只重打 Go 二进制
  ${SCRIPT_NAME} --clean                    # 清理交叉构建缓存

${BOLD}注意:${RESET}
  * 构建某个平台期间，宿主 dist/bin 会被暂时换出（备份到 dist/.bin.host-backup），
    构建结束（含失败/中断）自动还原；若上次中断遗留了备份，脚本启动时会先恢复它。
  * aarch64 的 rg 使用 gnu 版（上游 ripgrep 没有 aarch64-unknown-linux-musl 资产）。
  * vendored-openssl patch 只在本次交叉编译期间生效，退出时自动 git checkout 还原。
EOF
}

# =============================================================================
# 单个 arch 的完整构建流程
# =============================================================================
build_arch() {
    local arch="$1"
    local triple
    triple="$(arch_rust_triple "$arch")"

    stage "构建 arch=${arch}（rust target: ${triple}）"

    # 1) 依赖检查
    preflight_arch "$arch" || return 1

    # 2) codeseek 交叉编译（--skip-codeseek 时复用已有产物）
    if [[ "$SKIP_CODESEEK" == "1" ]]; then
        log_warn "--skip-codeseek：跳过 Rust 交叉编译，复用 ${CODESEEK_DIR}/target/${triple}/release/codeseek"
        if [[ ! -f "$CODESEEK_DIR/target/$triple/release/codeseek" ]]; then
            log_error "找不到已有 codeseek 产物: $CODESEEK_DIR/target/$triple/release/codeseek"
            return 1
        fi
    else
        build_codeseek_arch "$arch" || return 1
    fi

    # 3) 组装 staging，并换出宿主 dist/bin
    stage_arch_bin "$arch" || return 1
    swap_in_stage_bin "$arch" || return 1

    # 4) Go 构建；无论成功失败都立刻还原宿主 dist/bin
    local go_rc=0
    build_go_binary "$arch" || go_rc=1
    restore_host_dist_bin || true
    if [[ "$go_rc" != "0" ]]; then
        return 1
    fi

    # 5) 验证产物
    verify_artifact "$arch" "$OUT_DIR/$(arch_artifact_name "$arch")" || return 1
}

# =============================================================================
# 主入口
# =============================================================================
main() {
    # ---- 命令行解析（只支持长选项 + -a）----
    while [[ $# -gt 0 ]]; do
        case "$1" in
            -a|--arch)
                if [[ $# -lt 2 ]]; then
                    log_error "$1 需要一个参数: x86_64 | aarch64 | all"
                    exit 1
                fi
                ARCH_ARG="$2"
                shift 2
                ;;
            --arch=*)
                ARCH_ARG="${1#--arch=}"
                shift
                ;;
            --install-deps)
                INSTALL_DEPS=1
                shift
                ;;
            --skip-codeseek)
                SKIP_CODESEEK=1
                shift
                ;;
            --force-download)
                FORCE_DOWNLOAD=1
                shift
                ;;
            --clean)
                CLEAN_ONLY=1
                shift
                ;;
            -h|--help)
                show_help
                exit 0
                ;;
            *)
                log_error "未知参数: $1"
                printf '使用 %s --help 查看用法\n' "$SCRIPT_NAME" >&2
                exit 1
                ;;
        esac
    done

    case "$ARCH_ARG" in
        all)
            ARCH_LIST=(x86_64 aarch64)
            ;;
        x86_64|aarch64)
            ARCH_LIST=("$ARCH_ARG")
            ;;
        *)
            log_error "不支持的 --arch 取值: ${ARCH_ARG}（可选: x86_64 | aarch64 | all）"
            exit 1
            ;;
    esac

    # 先恢复上次中断遗留的 dist/bin 备份
    recover_leftover_backup

    if [[ "$CLEAN_ONLY" == "1" ]]; then
        do_clean
        exit 0
    fi

    # CODESEEK_LTO -> CARGO_PROFILE_RELEASE_LTO
    if [[ -n "${CODESEEK_LTO:-}" ]]; then
        export CARGO_PROFILE_RELEASE_LTO="$CODESEEK_LTO"
    fi

    log_info "项目根目录: ${ROOT}"
    log_info "宿主: $(uname -s) $(uname -m) | 目标架构: ${ARCH_LIST[*]}"
    if [[ -n "${CODESEEK_LTO:-}" ]]; then
        log_info "CODESEEK_LTO=${CODESEEK_LTO} -> CARGO_PROFILE_RELEASE_LTO"
    fi
    if [[ -n "${JOBS:-}" ]]; then
        log_info "JOBS=${JOBS}（透传 cargo -j）"
    fi

    # trap：退出/中断时保证还原 dist/bin 与 codeseek patch
    trap 'cleanup' EXIT
    trap 'log_warn "收到中断信号，退出并清理..."; exit 130' INT
    trap 'log_warn "收到终止信号，退出并清理..."; exit 143' TERM

    # 依赖预检（对所有目标 arch）
    local a
    for a in ${ARCH_LIST[@]+"${ARCH_LIST[@]}"}; do
        preflight_arch "$a" || exit 1
    done

    # vendored-openssl patch：只在最开始打一次，所有 arch 共用
    if [[ "$SKIP_CODESEEK" == "1" ]]; then
        log_warn "--skip-codeseek：跳过 vendored-openssl patch 与 cargo zigbuild"
    else
        apply_openssl_patch || exit 1
    fi

    # 逐个 arch 构建
    for a in ${ARCH_LIST[@]+"${ARCH_LIST[@]}"}; do
        build_arch "$a" || exit 1
    done

    # 所有 arch 构建完，先还原 patch（trap 里还会兜底一次，幂等）
    revert_openssl_patch

    print_summary
    log_ok "全部完成"
}

main "$@"
