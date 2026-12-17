#!/usr/bin/env bash
# Fails when a resource's attributes changed but its description did not.
base="origin/${BASE_REF:-main}"
warnings=""

description() {  # text between "# mgc_xxx (...)" and the first "## "
  awk '/^# mgc_/{f=1; next} /^## /{if(f) exit} f' | sed '/^$/d'
}
attributes() {   # "`name` (Type", without flags such as Sensitive; sorted
  awk '/^## Schema/{f=1} f' | grep -oE '^- `[a-z0-9_]+` \([A-Za-z ]+' | sort
}

for file in docs/resources/*.md docs/data-sources/*.md; do
  git cat-file -e "$base:$file" 2>/dev/null || continue   # new resource: skip
  old=$(git show "$base:$file")
  new=$(cat "$file")

  if [[ "$(attributes <<<"$old")" != "$(attributes <<<"$new")" ]] &&
     [[ "$(description <<<"$old")" == "$(description <<<"$new")" ]]; then
    changes=$(diff <(attributes <<<"$old") <(attributes <<<"$new") | grep '^[<>]' |
      sed -E 's/^< - (.*)$/  - removed: \1)/; s/^> - (.*)$/  - added: \1)/')
    warnings+="- \`$(basename "$file" .md)\`"$'\n'"$changes"$'\n'
  fi
done

[[ -z "$warnings" ]] && exit 0
printf '%s' "$warnings"
exit 1
