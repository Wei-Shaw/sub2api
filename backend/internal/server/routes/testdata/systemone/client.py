"""Exercise a loopback Sub2API test gateway using typesafe-sdk[zstd] 0.7.6."""
import re
import sys
from pathlib import Path

from typesafe_sdk import Box, Choice, Image, Noul, RetryPolicy, Score, TypeSafeClient

base, red, blue, mode = sys.argv[1:]
assert re.fullmatch(r"http://127\.0\.0\.1:\d+", base)
screen, example = Image(Path(red)), Image(Path(blue))
options = {"compression": False} if mode == "plain" else {}
with TypeSafeClient(api_key="local-test", base_url=base, model="QwenJev",
                    retry=RetryPolicy(max_retries=0), **options) as client:
    listing = client.models.list()
    assert listing.request_id
    assert [model.name for model in listing.models] == ["QwenJev"]
    result = client.system_one(
        state={"screen": screen},
        questions={"target": Box(instructions="Locate the button")} if mode == "box" else {
            "compare": Choice(instructions=f"Compare with {example}", criteria={
                "yes": {"example": [example]}, "no": {"example": []}}),
            "present": Noul(instructions="Is a screen visible?"),
            "rating": Score(instructions="Rate coverage", criteria=["none", "full"]),
        },
        extra_headers={"TypeSafe-Danger-Zone-Images": "true"},
    )
    assert result.request_id == "sdk-request"
    if mode == "box":
        assert result.boxes["target"].box.left == 0.3
    else:
        assert result.choices["compare"].choice == "yes"
        assert result.nouls["present"].noul == 0.75
        assert result.scores["rating"].score == 0.75
    assert (result.usage.input_tokens, result.usage.output_tokens) == (555, 0)
