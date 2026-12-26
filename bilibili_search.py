import re
import subprocess
import requests
from bs4 import BeautifulSoup

HEADERS = {
    "User-Agent": "Mozilla/5.0 (Linux; Android 16; Pixel 10) AppleWebKit/537.36 "
                  "(KHTML, like Gecko) Chrome/156.0.0.0 Mobile Safari/537.36",
    "Accept-Language": "en-US,en;q=0.9",
}


def to_seconds(duration):
    try:
        parts = [int(p) for p in duration.split(":")]
    except ValueError:
        return 0
    secs = 0
    for p in parts:
        secs = secs * 60 + p
    return secs


def search_bilibili(query):
    print(f"\n[*] Searching Bilibili for '{query}'...")
    url = f"https://www.bilibili.tv/en/search-result?q={requests.utils.quote(query)}"

    try:
        response = requests.get(url, headers=HEADERS, timeout=30)
    except requests.RequestException as e:
        print(f"[!] Network error: {e}")
        return []

    if response.status_code != 200:
        print(f"[!] Failed to fetch search page (Status: {response.status_code})")
        return []

    soup = BeautifulSoup(response.text, "html.parser")
    videos = []
    for li in soup.select("li.section__list__item"):
        link = li.select_one('a[href*="/video/"]')
        if not link:
            continue
        m = re.search(r"/video/(\d+)", link["href"])
        if not m:
            continue

        title_el = li.select_one("p.highlights")
        dur_el = li.select_one(".bstar-video-card__cover-mask-text")
        author_el = li.select_one(".bstar-video-card__nickname span")
        views_el = li.select_one("p.bstar-video-card__desc")

        videos.append({
            "aid": m.group(1),
            "title": title_el.get_text() if title_el else "Unknown",
            "duration": dur_el.get_text(strip=True) if dur_el else "N/A",
            "views": views_el.get_text().strip(" ·") if views_el else "N/A",
            "author": author_el.get_text(strip=True) if author_el else "Unknown",
        })
    return videos


def main():
    query = input("Enter movie or video name to search on Bilibili: ").strip()
    if not query:
        print("Search query cannot be empty.")
        return

    videos = search_bilibili(query)
    if not videos:
        print("\n[!] No videos found matching your query.")
        return

    only_long = input("Only show videos longer than 60 minutes (full movies)? (y/n): ").strip().lower()
    if only_long == "y":
        videos = [v for v in videos if to_seconds(v["duration"]) >= 3600]
        if not videos:
            print("\n[!] No full-length videos found.")
            return

    print(f"\nFound {len(videos)} results:\n" + "=" * 60)
    for idx, vid in enumerate(videos, 1):
        print(f"[{idx}] {vid['title']}")
        print(f"    Views: {vid['views']} | Duration: {vid['duration']} | Uploader: {vid['author']}")
        print(f"    URL: https://www.bilibili.tv/en/video/{vid['aid']}")
        print("-" * 60)

    try:
        choice = int(input("\nEnter the number of the video you want to select: "))
        if choice < 1 or choice > len(videos):
            print("[!] Invalid selection number.")
            return
    except ValueError:
        print("[!] Please enter a valid integer.")
        return

    selected = videos[choice - 1]
    video_url = f"https://www.bilibili.tv/en/video/{selected['aid']}"

    action = input(f"\nSelected: '{selected['title']}'\n"
                   "Do you want to [p]lay directly or [d]ownload? (p/d): ").strip().lower()

    if action == "p":
        print("\n[*] Launching mpv...")
        subprocess.run(["mpv", "--gpu-api=opengl", video_url])
    elif action == "d":
        print("\n[*] Starting yt-dlp download...")
        subprocess.run(["yt-dlp", "-c", "-R", "infinite", "--retry-sleep", "exp=1:30",
                        "--socket-timeout", "30", video_url])
    else:
        print("[!] Invalid option selected. Exiting.")


if __name__ == "__main__":
    main()
