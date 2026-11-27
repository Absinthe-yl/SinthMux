#!/usr/bin/env bash
# Issue a 24-hour login token for a user who lost all of theirs.
#   ./scripts/recovery-token.sh            # one user: print a token; several: interactive select
#   ./scripts/recovery-token.sh <user-id>  # token for that user
# Run on the Hub host from the repository root. Uses the same Docker Compose
# setup as scripts/docker-up.sh (public overlay included when present).
set -euo pipefail
cd "$(dirname "$0")/.."
env_file=deploy/.env.local
if [[ ! -f "$env_file" ]]; then
  printf '找不到 %s；请在运行 Hub 的机器上、仓库根目录执行。\n' "$env_file" >&2
  exit 1
fi
compose=(docker compose --env-file "$env_file" -f deploy/docker-compose.yml)
if grep -q '^SINTHMUX_SITE=' "$env_file" && [[ -f deploy/docker-compose.public.yml ]]; then
  compose+=(-f deploy/docker-compose.public.yml)
fi
if ! docker info >/dev/null 2>&1; then compose=(sudo "${compose[@]}"); fi

err_file="$(mktemp)"
trap 'rm -f "$err_file"' EXIT

status=0
token="$("${compose[@]}" exec -T hub /sinthmux-hub recovery-token "$@" 2>"$err_file")" || status=$?

if [[ $status -eq 2 && $# -eq 0 && -t 0 ]]; then
  ids=()
  labels=()
  while IFS= read -r line; do
    if [[ "$line" =~ ^[[:space:]]+([0-9a-fA-F]+)[[:space:]]+(.*)$ ]]; then
      ids+=("${BASH_REMATCH[1]}")
      labels+=("${BASH_REMATCH[2]}")
    fi
  done < "$err_file"

  if [[ ${#ids[@]} -gt 0 ]]; then
    printf '请选择要恢复的用户：\n' >&2
    for i in "${!ids[@]}"; do
      printf '  %d) %s\n' "$((i + 1))" "${labels[$i]}" >&2
    done
    while true; do
      read -r -p "输入编号 [1-${#ids[@]}]（直接回车取消）：" choice || exit 130
      if [[ -z "$choice" ]]; then
        printf '已取消。\n' >&2
        exit 130
      fi
      if [[ "$choice" =~ ^[0-9]+$ ]] && (( choice >= 1 && choice <= ${#ids[@]} )); then
        selected_id="${ids[$((choice - 1))]}"
        break
      fi
      printf '无效编号，请输入 1 到 %d 之间的数字。\n' "${#ids[@]}" >&2
    done
    token="$("${compose[@]}" exec -T hub /sinthmux-hub recovery-token "$selected_id")"
    status=0
  fi
fi

if [[ $status -ne 0 ]]; then
  cat "$err_file" >&2
  exit "$status"
fi

printf '\n恢复令牌（24 小时内有效，仅显示这一次）：\n\n  %s\n\n粘贴到登录页的输入框里登录；登录后到“登录令牌”新建一个长期令牌并妥善保存。\n' "$token"
