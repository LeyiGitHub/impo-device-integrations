"""Match spoken IMPO service names only in the leading invocation slot."""
import re
from pypinyin import lazy_pinyin

PUNCTUATION = re.compile(r"[\s，。！？、,:;!?（）()]")
SERVICE_SLOT = re.compile(
    r"^(?:你好)?(?:小新|你|请|麻烦|帮我|不要|别|不用|不需要|无需)*"
    r"(?:去找|去|找一下|找|问问|问一下|问|叫|让|看看|看下|查一下|到|在)?"
    r"(?P<name>(?:一某|一莫)?(?:impo|[\u4e00-\u9fff]{2}))", re.I)


def normalize_impo_name(text):
    indexed = [(c, n) for n, c in enumerate(text) if not PUNCTUATION.fullmatch(c)]
    compact = "".join(c for c, _ in indexed)
    match = SERVICE_SLOT.match(compact)
    if match is None:
        return text
    name = match["name"]
    if name.startswith(("一某", "一莫")):
        name = name[2:]
    if name.lower() != "impo":
        syllables = lazy_pinyin(name)
        if len(syllables) != 2 or syllables[0] not in {"ying", "yin", "yi"} or syllables[1] != "nuo":
            return text
    stop = match.end("name")
    tail = compact[stop:]
    if name.lower() != "impo" and tail.lower().startswith("impo"):
        stop += 4
    elif name.lower() == "impo" and len(tail) >= 2:
        other = lazy_pinyin(tail[:2])
        if len(other) == 2 and other[0] in {"ying", "yin", "yi"} and other[1] == "nuo":
            stop += 2
    start = indexed[match.start("name")][1]
    end = indexed[stop - 1][1] + 1
    if stop > match.end("name") and end < len(text) and text[end] in ")）" and any(c in text[start:end] for c in "(（"):
        end += 1
    return text[:start] + "应诺" + text[end:]
