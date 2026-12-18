#!/usr/bin/env bash
# Проверка порогов покрытия по файлам core-модулей и по проекту в целом.
#
# Использование:
#   ./scripts/check_coverage.sh [coverage.out]
#
# Пороги (в процентах): core-модули — 80, file_store — 90, всего — 80.
# Профиль создаёт `make test-cover` (go test -coverprofile=coverage.out).
set -euo pipefail

cd "$(dirname "$0")/.."
PROFILE="${1:-coverage.out}"
TOTAL_MIN="${TOTAL_MIN:-80}"

if [ ! -f "$PROFILE" ]; then
	echo "Нет профиля покрытия $PROFILE: сначала выполните make test-cover" >&2
	exit 2
fi

# Покрытие файла = доля покрытых операторов (из профиля go test).
file_cov() {
	awk -v pat="$1" 'NR>1 && $1 ~ pat {n=$2; tot+=n; if ($3>0) cov+=n}
		END {if (tot==0) print "0.0"; else printf "%.1f", 100*cov/tot}' "$PROFILE"
}

fail=0
check() { # имя шаблон порог
	local value
	value=$(file_cov "$2")
	if awk -v v="$value" -v m="$3" 'BEGIN{exit !(v+0 >= m+0)}'; then
		printf '  ok    %-16s %6s%%  (порог %s%%)\n' "$1" "$value" "$3"
	else
		printf '  FAIL  %-16s %6s%%  (порог %s%%)\n' "$1" "$value" "$3"
		fail=1
	fi
}

echo "==> Покрытие core-модулей"
check "stage_manager"   'app/stage_manager\\.go:'   80
check "context_builder" 'app/context_builder\\.go:' 80
check "context_story"   'app/context_story\\.go:'   80
check "code_generator"  'app/code_generator\\.go:'  80
check "file_store"      'storage/file_store\\.go:'  90
check "markdown"        'storage/markdown\\.go:'    90
check "mcp"             'infrastructure/mcp/.*\\.go:' 80

total=$(go tool cover -func="$PROFILE" | awk '/^total:/ {gsub("%","",$3); print $3}')
if awk -v v="$total" -v m="$TOTAL_MIN" 'BEGIN{exit !(v+0 >= m+0)}'; then
	printf '  ok    %-16s %6s%%  (порог %s%%)\n' "всего" "$total" "$TOTAL_MIN"
else
	printf '  FAIL  %-16s %6s%%  (порог %s%%)\n' "всего" "$total" "$TOTAL_MIN"
	fail=1
fi

exit "$fail"
