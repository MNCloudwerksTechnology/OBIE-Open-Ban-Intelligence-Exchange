# shellcheck shell=sh
# The release API of a forge, for publish-release.sh and sign-release.sh,
# which source this file: Gitea (GITEA_ACTIONS=true) or GitHub.
#
# Environment: TOKEN, SERVER_URL, REPO (owner/name), TAG (vX.Y.Z[-pre]); on
# GitHub also GITHUB_API_URL. Needs curl and jq. JSON goes through printf: the
# echo of some shells turns the \n in it into line breaks.

if [ "${GITEA_ACTIONS:-}" = true ]; then
	api="${SERVER_URL:?}/api/v1"
else
	api=${GITHUB_API_URL:-https://api.github.com}
fi

# request <method> <url> [curl args...] prints the response body and fails
# on an HTTP error.
request() {
	method=$1
	url=$2
	shift 2
	curl --fail-with-body --silent --show-error --location -X "$method" \
		-H "Authorization: token $TOKEN" -H "Accept: application/json" "$@" "$url"
}

# find_release prints the release of TAG, a draft included, or nothing if
# there is none. Any answer but "found" and "not found" fails.
find_release() {
	answer=$(curl --silent --show-error --location -w '\n%{http_code}' \
		-H "Authorization: token $TOKEN" -H "Accept: application/json" "$api/repos/$REPO/releases/tags/$TAG") || return 1
	status=${answer##*
}
	case "$status" in
	200) printf '%s\n' "${answer%
*}" ;;
	404)
		# GitHub finds a draft only in the list. A draft is recent: it
		# is on the first page.
		drafts=$(request GET "$api/repos/$REPO/releases?per_page=100&limit=50") || return 1
		printf '%s\n' "$drafts" | jq --arg tag "$TAG" 'map(select(.tag_name == $tag)) | first // empty'
		;;
	*)
		echo "looking up the release of $TAG failed with HTTP $status: ${answer%
*}" >&2
		return 1
		;;
	esac
}

# has_asset <release> <name> tells whether the release has the file.
has_asset() {
	printf '%s\n' "$1" | jq -e --arg n "$2" 'any(.assets[]?; .name == $n)' >/dev/null
}

# upload_asset <release> <file> attaches the file.
upload_asset() {
	asset=$(basename "$2")
	if [ "${GITEA_ACTIONS:-}" = true ]; then
		request POST "$api/repos/$REPO/releases/$(printf '%s\n' "$1" | jq -r .id)/assets?name=$asset" \
			-F "attachment=@$2" >/dev/null
	else
		request POST "$(printf '%s\n' "$1" | jq -r .upload_url | sed 's/{.*}//')?name=$asset" \
			-H "Content-Type: application/octet-stream" --data-binary "@$2" >/dev/null
	fi
}

# download_asset <release> <name> <file> downloads an attached file, of a
# draft too.
download_asset() {
	if [ "${GITEA_ACTIONS:-}" = true ]; then field=browser_download_url; else field=url; fi
	from=$(printf '%s\n' "$1" | jq -r --arg n "$2" --arg f "$field" '.assets[] | select(.name == $n) | .[$f]')
	[ -n "$from" ] || {
		echo "the release of $TAG has no file $2" >&2
		return 1
	}
	curl --fail --silent --show-error --location -o "$3" \
		-H "Authorization: token $TOKEN" -H "Accept: application/octet-stream" "$from"
}
