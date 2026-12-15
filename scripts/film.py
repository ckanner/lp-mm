"""Edit CDP frames after the business assertions pass. No audio, authentication or desktop."""
import json
from pathlib import Path
import shutil
import subprocess

from local_demo import PROJECT, require


def timeline(events):
    require(events and len(events) <= 1200 and sorted(set(c for c, _ in events)) == list(range(1, 10)),
            "录屏章节不完整")
    result = []
    for scene in range(1, 10):
        ids = [i for i, (chapter, _) in enumerate(events) if chapter == scene]
        require(ids == list(range(len(result), len(result) + len(ids))), "录屏章节顺序不符")
        # Preserve every click. Cap long waits and hold the outcome for reading.
        ticks = [min(15, max(1, round((events[i + 1][1] - events[i][1]) / 40))) for i in ids[:-1]]
        ticks.append(max(45, 120 - sum(ticks)))
        for i, duration in zip(ids, ticks):
            result.append((i, scene, duration))
    return result


def playlist(directory, name, clips):
    text = "ffconcat version 1.0\n"
    for frame, ticks in clips:
        text += f"file '{frame}'\nduration {ticks / 25:.2f}\n"
    (directory / name).write_text(text + f"file '{frame}'\n")


def render(root, destination):
    folder = root / "film"
    target = Path(destination)
    require(target.is_absolute() and target == target.resolve() and not target.is_relative_to(PROJECT)
            and target.suffix == ".mp4" and not target.exists() and not target.is_symlink(),
            "输出需为仓库外、不存在的 MP4 绝对路径")
    ffmpeg = shutil.which("ffmpeg")
    require(ffmpeg, "录屏需要本地 ffmpeg 和 libx264")
    frames = timeline(json.loads((folder / "timeline.json").read_bytes()))
    playlist(folder, "frames.txt", [(f"{i}.jpg", t) for i, _, t in frames])
    playlist(folder, "titles.txt", [(f"title{n}.png", sum(t for _, j, t in frames if j == n)) for n in range(1, 10)])
    subprocess.run([ffmpeg, "-nostdin", "-n", "-v", "error", "-f", "concat", "-i", "frames.txt",
                    "-f", "concat", "-i", "titles.txt", "-filter_complex",
                    "[0:v]fps=25,format=yuv420p[screen];[1:v]fps=25,format=yuv420p[caption];"
                    "[screen][caption]vstack=inputs=2:shortest=1", "-an", "-map_metadata", "-1",
                    "-c:v", "libx264", "-crf", "17", "-threads", "3", "-movflags", "+faststart", "demo.mp4"],
                   cwd=folder, check=True, timeout=180)
    with (folder / "demo.mp4").open("rb") as src, target.open("xb") as dst:
        shutil.copyfileobj(src, dst)
    print(f"已剪辑 9 个章节，保留 {len(frames)} 个浏览器采样画面")
