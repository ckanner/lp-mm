"""Install a locked Playwright browser on Ubuntu 24.04 CI runners."""
import os
from pathlib import Path
import subprocess
import sys

WEB = Path(__file__).resolve().parents[1] / "web"

# Playwright 1.66.0, ubuntu24.04-x64. Preserve first occurrence order in
# tools + browser, including packages shared with the font dependencies.
TOOLS = """
xvfb fonts-noto-color-emoji fonts-unifont libfontconfig1 libfreetype6
xfonts-cyrillic xfonts-scalable fonts-liberation fonts-ipafont-gothic
fonts-wqy-zenhei fonts-tlwg-loma-otf fonts-freefont-ttf
""".split()
PACKAGES = {
    "chromium": TOOLS + """
libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64
libcairo2 libcups2t64 libdbus-1-3 libdrm2 libgbm1 libglib2.0-0t64
libnspr4 libnss3 libpango-1.0-0 libx11-6 libxcb1 libxcomposite1
libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2
""".split(),
    "firefox": TOOLS + """
libasound2t64 libatk1.0-0t64 libavcodec60 libcairo-gobject2 libcairo2 libdbus-1-3
libgdk-pixbuf-2.0-0 libglib2.0-0t64 libgtk-3-0t64 libpango-1.0-0 libpangocairo-1.0-0
libx11-6 libx11-xcb1 libxcb-shm0 libxcb1 libxcomposite1 libxcursor1 libxdamage1
libxext6 libxfixes3 libxi6 libxrandr2 libxrender1
""".split(),
    "webkit": TOOLS + """
gstreamer1.0-libav gstreamer1.0-plugins-bad gstreamer1.0-plugins-base
gstreamer1.0-plugins-good libicu74 libatomic1 libatk-bridge2.0-0t64 libatk1.0-0t64
libcairo-gobject2 libcairo2 libdbus-1-3 libdrm2 libenchant-2-2 libepoxy0
libevent-2.1-7t64 libflite1 libgbm1 libgdk-pixbuf-2.0-0 libgles2 libglib2.0-0t64
libgstreamer-gl1.0-0 libgstreamer-plugins-bad1.0-0 libgstreamer-plugins-base1.0-0
libgstreamer1.0-0 libgtk-4-1 libharfbuzz-icu0 libharfbuzz0b libhyphen0
libjpeg-turbo8 liblcms2-2 libmanette-0.2-0 libopus0 libpango-1.0-0
libpangocairo-1.0-0 libpng16-16t64 libsecret-1-0 libvpx9 libwayland-client0
libwayland-egl1 libwayland-server0 libwebp7 libwebpdemux2 libwoff1 libx11-6
libxkbcommon0 libxml2 libxslt1.1 libx264-164 libavif16
""".split(),
}


def install(args):
    if args in (["--only-shell"], ["--no-shell"]):
        browser = "chromium"
        args = [*args, browser]
    elif args in (["firefox"], ["webkit"]):
        browser = args[0]
    else:
        raise ValueError("expected one Chromium variant, firefox or webkit")
    if (os.environ.get("GITHUB_ACTIONS"), os.environ.get("RUNNER_OS"),
            os.environ.get("RUNNER_ARCH")) != ("true", "Linux", "X64"):
        raise ValueError("expected the Ubuntu 24.04 x64 CI runner")
    # Keep the runner's Ubuntu mirror, suites, keyring and signature checks.
    # Restrict these two commands only. Never edit global repository settings.
    source = Path("/etc/apt/sources.list.d/ubuntu.sources")
    if not source.is_file():
        raise ValueError("runner is missing its Ubuntu source file")
    apt = ["sudo", "-n", "apt-get", "-o", f"Dir::Etc::sourcelist={source}",
           "-o", "Dir::Etc::sourceparts=-"]
    subprocess.run([*apt, "update", "--error-on=any", "--no-list-cleanup"], check=True)
    subprocess.run([*apt, "install", "-y", "--no-install-recommends", "--no-remove", *PACKAGES[browser]],
                   check=True)
    # Python execve cannot rely on a shell fallback for the runner's pnpm
    # launcher. Invoke the project-local CLI with the workflow's pinned Node.
    cli = ["node", "node_modules/@playwright/test/cli.js"]
    subprocess.run([*cli, "install-deps", "--dry-run", browser], cwd=WEB, check=True)
    subprocess.run([*cli, "install", *args], cwd=WEB, check=True)


if __name__ == "__main__":
    install(sys.argv[1:])
