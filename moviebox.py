#!/usr/bin/env python3
"""Interactive movie & series searcher, season/episode picker, player, and downloader."""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from typing import Any

SEARCH_URL = "https://h5-api.aoneroom.com/wefeed-h5api-bff/subject/search"
DETAIL_URL = "https://h5-api.aoneroom.com/wefeed-h5api-bff/detail"
PLAY_URL = "https://movieboxhd.net/wefeed-h5api-bff/subject/play"
ORIGIN = "https://movieboxhd.net"
UA = (
    "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36"
)
DEFAULT_BEARER = (
    "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9."
    "eyJ1aWQiOjY4Mzg0Mjc4NjQ5NDMwMTg5MTIsImF0cCI6MywiZXh0IjoiMTc5MjkzMTI1MCIs"
    "ImV4cCI6MTgwMDcwNzI1MCwiaWF0IjoxNzkyOTMwOTUwfQ."
    "1-R2hRl9IEfB9xdMPoiVdGsgtwHTcuoMXplQxQUgKS0"
)
DEFAULT_COOKIE_EXTRA = (
    "_ga=GA1.1.1235777456.1792931256; i18n_lang=en; "
    "_ga_10CEP3VR82=GS2.1.s1798269973$o5$g1$t1798271836$j24$l0$h0"
)


@dataclass
class Stream:
    res: str
    fmt: str
    codec: str
    size: int
    duration: int
    vip_locked: bool
    url: str
    referer: str


@dataclass
class TitleItem:
    sid: str
    subject_type: int
    title: str
    detail_path: str
    duration: int
    release: str
    max_se: int = 0
    max_ep: int = 0

    @property
    def is_series(self) -> bool:
        return self.subject_type == 2 or self.max_se > 0

    def referer(self, se: int = 0, ep: int = 0) -> str:
        slug = self.detail_path or self.sid
        params: dict[str, Any] = {
            "id": self.sid,
            "page_from": "search_detail",
            "type": "/movie/detail",
        }
        if self.is_series:
            params["se"] = se
            params["ep"] = ep
        return f"{ORIGIN}/play/{slug}?{urllib.parse.urlencode(params)}"


def req_raw_urllib(
    url: str, headers: dict[str, str], payload: dict[str, Any] | None = None
) -> tuple[int, str]:
    data = json.dumps(payload).encode("utf-8") if payload is not None else None
    method = "POST" if payload is not None else "GET"
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.status, resp.read().decode("utf-8", errors="replace")
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read().decode("utf-8", errors="replace")
    except urllib.error.URLError as exc:
        raise RuntimeError(f"Network error: {exc.reason}") from exc


def fetch_json_via_curl(url: str, headers: dict[str, str], cookie: str | None = None) -> str:
    cmd = ["curl", "-sS", "-L", "--url", url]
    if cookie:
        cmd.extend(["-b", cookie])
    for k, v in headers.items():
        if k.lower() == "cookie":
            continue
        cmd.extend(["-H", f"{k}: {v}" if v != "" else f"{k};"])
    proc = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
    if proc.returncode != 0:
        raise RuntimeError(proc.stderr.strip() or f"curl exited {proc.returncode}")
    return proc.stdout


def build_cookie(bearer: str, custom_cookie: str) -> str:
    if custom_cookie.strip():
        return custom_cookie.strip()
    enc_jwt = urllib.parse.quote(f'"{bearer}"', safe="")
    return f"mb_token={enc_jwt}; {DEFAULT_COOKIE_EXTRA}"


def search_all(keyword: str, bearer: str, subject_type: int, per_page: int = 28) -> list[TitleItem]:
    headers = {
        "accept": "application/json",
        "accept-language": "en-US,en;q=0.9",
        "authorization": f"Bearer {bearer}",
        "content-type": "application/json",
        "origin": ORIGIN,
        "referer": f"{ORIGIN}/web/searchResult?keyword={urllib.parse.quote(keyword)}",
        "user-agent": UA,
        "x-client-info": '{"timezone":"Africa/Lusaka"}',
        "x-no-high-risk-restrict": "0",
        "x-request-lang": "en",
        "x-u-aid": "08f546ee-2902-4d5a-8e4a-f8bf615e4fdf",
        "x-vip-restrict": "0",
    }
    items_out: list[TitleItem] = []
    seen: set[str] = set()
    page = 1

    while True:
        status, raw = req_raw_urllib(
            SEARCH_URL,
            headers,
            {
                "keyword": keyword,
                "page": page,
                "perPage": per_page,
                "subjectType": subject_type,
            },
        )
        if status != 200:
            raise RuntimeError(f"Search HTTP {status}: {raw[:300]}")
        body = json.loads(raw)
        if body.get("code") != 0:
            raise RuntimeError(body.get("message") or "search failed")

        data = body.get("data") or {}
        items = data.get("items") or []
        for it in items:
            sid = str(it.get("subjectId", ""))
            if not sid or sid in seen:
                continue
            stype = int(it.get("subjectType") or subject_type)
            if stype == 6:  # skip music/clips
                continue
            seen.add(sid)
            upd = it.get("updateInfo") or {}
            items_out.append(
                TitleItem(
                    sid=sid,
                    subject_type=stype,
                    title=str(it.get("title", "Untitled")),
                    detail_path=str(it.get("detailPath", "")),
                    duration=int(it.get("duration") or 0),
                    release=str(it.get("releaseDate") or ""),
                    max_se=int(upd.get("maxSe") or it.get("season") or 0),
                    max_ep=int(upd.get("maxEp") or 0),
                )
            )

        pager = data.get("pager") or {}
        print(
            f"  [page {page}] +{len(items)} "
            f"(matched {len(items_out)}, total {pager.get('totalCount', '?')})"
        )
        if not pager.get("hasMore") or not items:
            break
        try:
            page = int(pager.get("nextPage") or page + 1)
        except ValueError:
            page += 1

    return items_out


def get_seasons(item: TitleItem, bearer: str) -> dict[int, int]:
    """Return {season_num: max_episode} from /detail."""
    q = urllib.parse.urlencode({"detailPath": item.detail_path})
    url = f"{DETAIL_URL}?{q}"
    headers = {
        "accept": "application/json",
        "accept-language": "en-US,en;q=0.9",
        "authorization": f"Bearer {bearer}",
        "origin": ORIGIN,
        "priority": "u=1, i",
        "referer": item.referer(0, 0),
        "user-agent": UA,
        "x-client-info": '{"timezone":"Africa/Lusaka"}',
        "x-fetc-url": "h5sec\xa0",
        "x-fetch-thief": "everyday\xa0",
        "x-no-high-risk-restrict": "0",
        "x-request-lang": "en",
        "x-u-aid": "08f546ee-2902-4d5a-8e4a-f8bf615e4fdf",
        "x-vip-restrict": "0",
        "x-watch-restrict": "0",
    }
    raw = fetch_json_via_curl(url, headers) if shutil.which("curl") else req_raw_urllib(url, headers)[1]
    body = json.loads(raw)
    data = body.get("data") or {}
    seasons_map: dict[int, int] = {}
    for s in ((data.get("resource") or {}).get("seasons") or []):
        se_num = int(s.get("se") or 0)
        max_ep = int(s.get("maxEp") or 0)
        if se_num > 0:
            seasons_map[se_num] = max(seasons_map.get(se_num, 0), max_ep)
    if not seasons_map and item.max_se > 0:
        for se_num in range(1, item.max_se + 1):
            seasons_map[se_num] = item.max_ep or 24
    return seasons_map


def get_streams(
    item: TitleItem,
    bearer: str,
    cookie: str,
    se: int = 0,
    ep: int = 0,
    debug: bool = False,
) -> tuple[list[Stream], dict[str, Any]]:
    query = urllib.parse.urlencode(
        {
            "subjectId": item.sid,
            "se": se,
            "ep": ep,
            "detailPath": item.detail_path,
            "streamSignType": 1,
        }
    )
    referer = item.referer(se, ep)
    headers = {
        "accept": "application/json",
        "accept-language": "en-US,en;q=0.9",
        "authorization": f"Bearer {bearer}",
        "priority": "u=1, i",
        "referer": referer,
        "sec-ch-ua": '"Google Chrome";v="159", "Not/A)Brand";v="8", "Chromium";v="159"',
        "sec-ch-ua-mobile": "?0",
        "sec-ch-ua-platform": '"Linux"',
        "sec-fetch-dest": "empty",
        "sec-fetch-mode": "cors",
        "sec-fetch-site": "same-origin",
        "user-agent": UA,
        "x-client-info": '{"timezone":"Africa/Lusaka"}',
        "x-fetc-url": "h5sec\xa0",
        "x-fetch-thief": "everyday\xa0",
        "x-no-high-risk-restrict": "0",
        "x-request-lang": "en",
        "x-source": "",
        "x-u-aid": "08f546ee-2902-4d5a-8e4a-f8bf615e4fdf",
        "x-vip-restrict": "0",
    }
    url = f"{PLAY_URL}?{query}"

    if shutil.which("curl"):
        raw = fetch_json_via_curl(url, headers, cookie)
    else:
        headers["cookie"] = cookie
        status, raw = req_raw_urllib(url, headers)
        if status != 200:
            raise RuntimeError(f"Play HTTP {status}: {raw[:300]}")

    body = json.loads(raw)
    data = body.get("data") or {}
    meta = {
        "adFree": (data.get("playConfig") or {}).get("adFree"),
        "maxResolution": (data.get("playConfig") or {}).get("maxResolution"),
    }
    raw_streams = data.get("streams") or []

    if debug:
        print(
            f"[PLAY DEBUG] se={se} ep={ep} code={body.get('code')} "
            f"streams={len(raw_streams)} meta={meta}"
        )

    streams: list[Stream] = []
    for s in raw_streams:
        s_url = str(s.get("url") or "").strip()
        dur = int(s.get("duration") or 0)
        if s_url and "macdn.aoneroom.com" in s_url and dur <= 60:
            continue
        streams.append(
            Stream(
                res=str(s.get("resolutions") or "?"),
                fmt=str(s.get("format") or "MP4"),
                codec=str(s.get("codecName") or "h264"),
                size=int(s.get("size") or 0),
                duration=dur or item.duration,
                vip_locked=bool(s.get("vipLocked")),
                url=s_url,
                referer=referer,
            )
        )

    if not streams:
        print(f"[PLAY DEBUG] No real streams found.\n{raw[:500]}")
    return streams, meta


def fmt_size(b: int) -> str:
    if b <= 0:
        return "n/a"
    return f"{b / (1024**3):.2f} GB" if b >= 1024**3 else f"{b / (1024**2):.1f} MB"


def fmt_dur(s: int) -> str:
    if s <= 0:
        return "n/a"
    h, rem = divmod(s, 3600)
    m, sec = divmod(rem, 60)
    return f"{h}:{m:02d}:{sec:02d}" if h else f"{m}:{sec:02d}"


def safe_name(s: str) -> str:
    return re.sub(r'[\\/:*?"<>|\s]+', "_", s).strip("_") or "media"


def play_stream(st: Stream, gpu_api: str | None) -> None:
    if shutil.which("mpv"):
        cmd = [
            "mpv",
            f"--http-header-fields=Origin: {ORIGIN},Referer: {st.referer}",
            f"--user-agent={UA}",
        ]
        if gpu_api:
            cmd.append(f"--gpu-api={gpu_api}")
        cmd.append(st.url)
        subprocess.call(cmd)
        return
    if shutil.which("vlc"):
        subprocess.call(
            ["vlc", f"--http-referrer={st.referer}", f"--http-user-agent={UA}", st.url]
        )
        return
    print("Install mpv or vlc to play streams.")


def download_stream(st: Stream, label: str, out_dir: str) -> None:
    os.makedirs(out_dir, exist_ok=True)
    suffix = f"{safe_name(st.res)}p.mp4" if st.res.isdigit() else f"{safe_name(st.res)}.mp4"
    out_path = os.path.join(out_dir, f"{safe_name(label)}-{suffix}")
    cmd = [
        "curl", "-L", "--fail", "-C", "-", "-o", out_path, st.url,
        "-H", "accept: */*",
        "-H", "accept-language: en-US,en;q=0.9",
        "-H", f"origin: {ORIGIN}",
        "-H", "priority: i",
        "-H", "range: bytes=0-",
        "-H", f"referer: {st.referer}",
        "-H", f"user-agent: {UA}",
    ]
    if subprocess.call(cmd) == 0:
        print(f"Downloaded: {out_path}")


def main() -> int:
    ap = argparse.ArgumentParser(description="Search movies & series, play, or download.")
    ap.add_argument("--bearer", default=os.environ.get("MOVIE_BEARER", DEFAULT_BEARER))
    ap.add_argument("--cookie", default=os.environ.get("MOVIE_COOKIE", ""))
    ap.add_argument("--type", choices=["movie", "series", "all"], default="all")
    ap.add_argument("--out-dir", default="./downloads")
    ap.add_argument("--gpu-api", default=None)
    ap.add_argument("--debug", action="store_true")
    args = ap.parse_args()

    type_map = {"movie": 1, "series": 2, "all": 0}
    subject_type = type_map[args.type]
    cookie = build_cookie(args.bearer, args.cookie)

    while True:
        kw = input("\nSearch movie/series ('q' to quit): ").strip()
        if kw.lower() in {"q", "quit", ""}:
            return 0

        try:
            items = search_all(kw, args.bearer, subject_type)
        except Exception as exc:
            print(f"Search error: {exc}")
            continue
        if not items:
            print("No titles returned.")
            continue

        for i, it in enumerate(items, 1):
            kind = "TV" if it.is_series else "MOVIE"
            print(f"{i:>3}. [{kind}] {it.title} [{it.release or '?'} | id={it.sid}]")

        while True:
            sel = input(f"\nSelect [1-{len(items)}], 's' search, 'q' quit: ").strip().lower()
            if sel in {"q", "quit"}:
                return 0
            if sel == "s":
                break
            if not sel.isdigit() or not (1 <= int(sel) <= len(items)):
                continue

            item = items[int(sel) - 1]
            se, ep = 0, 0
            label = item.title

            if item.is_series:
                try:
                    seasons = get_seasons(item, args.bearer)
                except Exception as exc:
                    print(f"Detail lookup failed: {exc}")
                    seasons = {}
                if seasons:
                    print("Seasons:", ", ".join(f"S{k}({v} ep)" for k, v in sorted(seasons.items())))
                s_in = input("Season # (default 1, 'b' back): ").strip().lower()
                if s_in == "b":
                    continue
                se = int(s_in) if s_in.isdigit() and int(s_in) > 0 else 1
                max_ep = seasons.get(se, item.max_ep or 24)
                e_in = input(f"Episode # [1-{max_ep}] (default 1, 'b' back): ").strip().lower()
                if e_in == "b":
                    continue
                ep = int(e_in) if e_in.isdigit() and int(e_in) > 0 else 1
                label = f"{item.title}-S{se:02d}E{ep:02d}"

            try:
                streams, meta = get_streams(item, args.bearer, cookie, se, ep, args.debug)
            except Exception as exc:
                print(f"Play lookup failed: {exc}")
                continue
            if not streams:
                print("No streams returned.")
                continue

            print(
                f"\nQualities for {label} "
                f"(adFree={meta.get('adFree')}, maxRes={meta.get('maxResolution')}):"
            )
            for i, s in enumerate(streams, 1):
                locked = s.vip_locked or not s.url
                status = "VIP LOCKED" if locked else "UNLOCKED"
                print(f"  {i}. {s.res}p {s.fmt} ({s.codec}) | {fmt_size(s.size)} | {fmt_dur(s.duration)} | {status}")

            qsel = input("Quality # (or 'b' back): ").strip().lower()
            if qsel == "b" or not qsel.isdigit():
                continue
            idx = int(qsel) - 1
            if not (0 <= idx < len(streams)):
                continue

            chosen = streams[idx]
            if chosen.vip_locked or not chosen.url:
                print("Selected quality is VIP-locked or missing a URL.")
                continue

            while True:
                act = input("[p]lay, [d]ownload, [b]ack: ").strip().lower()
                if act == "b":
                    break
                if act == "p":
                    play_stream(chosen, args.gpu_api)
                elif act == "d":
                    download_stream(chosen, label, args.out_dir)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        print("\nInterrupted.")
        sys.exit(130)
