"""Install the two locked Chromium variants on the Ubuntu 24.04 CI runners."""
import os
from pathlib import Path
import subprocess
import sys

WEB = Path(__file__).resolve().parents[1] / "web"

# Playwright 1.66.0, ubuntu24.04-x64, tools + chromium. Let Playwright
# independently check this list before downloading its pinned browser.
PACKAGES = """
xvfb fonts-noto-color-emoji fonts-unifont libfontconfig1 libfreetype6
xfonts-cyrillic xfonts-scalable fonts-liberation fonts-ipafont-gothic
fonts-wqy-zenhei fonts-tlwg-loma-otf fonts-freefont-ttf
libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64
libcairo2 libcups2t64 libdbus-1-3 libdrm2 libgbm1 libglib2.0-0t64
libnspr4 libnss3 libpango-1.0-0 libx11-6 libxcb1 libxcomposite1
libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2
""".split()


def install(args):
    if args not in (["--only-shell"], ["--no-shell"]):
        raise ValueError("expected one Chromium variant")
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
    subprocess.run([*apt, "install", "-y", "--no-install-recommends", "--no-remove", *PACKAGES],
                   check=True)
    # Python execve cannot rely on a shell fallback for the runner's pnpm
    # launcher. Invoke the project-local CLI with the workflow's pinned Node.
    cli = ["node", "node_modules/@playwright/test/cli.js"]
    subprocess.run([*cli, "install-deps", "--dry-run", "chromium"], cwd=WEB, check=True)
    subprocess.run([*cli, "install", *args, "chromium"], cwd=WEB, check=True)


if __name__ == "__main__":
    install(sys.argv[1:])
