"""Wait for GitHub to index the release before the workflow runs gh release verify."""

import base64
import json
import os
import time
from urllib.error import HTTPError
from urllib.request import Request, urlopen


def get(path):
    request = Request(
        f"https://api.github.com/repos/{os.environ['GITHUB_REPOSITORY']}/{path}",
        headers={"Authorization": f"Bearer {os.environ['GH_TOKEN']}"},
    )
    with urlopen(request, timeout=20) as response:
        return json.load(response)


def indexed(sha, tag):
    try:
        page = get(f"attestations/sha1:{sha}?predicate_type=release&per_page=100")
    except HTTPError as error:
        # The digest endpoint returns 404 when no attestations exist yet.
        if error.code == 404:
            error.close()
            return False
        raise

    # Match the CLI's release lookup. Only gh release verify can establish authenticity.
    for entry in page["attestations"]:
        if entry["initiator"] == "github":
            payload = entry["bundle"]["dsseEnvelope"]["payload"]
            if json.loads(base64.b64decode(payload, validate=True))["predicate"]["tag"] == tag:
                return True
    return False


def wait(tag):
    sha = get(f"git/ref/tags/{tag}")["object"]["sha"]
    for delay in (0, 5, 10, 20, 30, 60):
        if delay:
            print(f"Waiting {delay}s for the release attestation for {tag}", flush=True)
            time.sleep(delay)
        if indexed(sha, tag):
            return
    raise SystemExit(
        f"::error::Release {tag} is published but its attestation is still unavailable. "
        "Re-run only the failed verification job."
    )


if __name__ == "__main__":
    wait(os.environ["RELEASE_TAG"])
