#!/bin/bash
# Volání jádra použitá zkouškami proti seznamu, který Android aplikacím dovoluje. Za cizí volání Android aplikaci ukončí.
# Ostatní rozdíly jsou jen jiné názvy na x86 a knihovna Linuxu; faccessat2 Go na Androidu samo vynechává.
set -eu; cd "$(dirname "$0")/.."; D=$(mktemp -d); trap 'rm -rf $D' EXIT; export LC_ALL=C
for b in folder node; do go test -c -o $D/$b.test ./internal/$b; (cd internal/$b; strace -f -qq -c -o $D/$b.txt $D/$b.test -test.short > /dev/null 2>&1) || echo "$b: pod strace něco neprošlo, volání platí"; done
zname='^(access|arch_prctl|clone3|faccessat2|fstat|newfstatat|rseq|set_robust_list|total)$'
awk 'NF>=5 && $1 ~ /^[0-9]/ {print $NF}' $D/folder.txt $D/node.txt | sort -u | comm -23 - <(sort -u testy/android-volani.txt) | grep -Ev "$zname" > $D/navic || true
[ ! -s $D/navic ] || { echo "Android nedovolí:"; cat $D/navic; exit 1; }; echo "volání v pořádku"
