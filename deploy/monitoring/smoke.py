"""Run the checked-in monitoring chain with isolated, synthetic input."""
import json
import os
from pathlib import Path
import secrets
import subprocess
import time
from urllib.request import ProxyHandler, build_opener

ROOT = Path(__file__).resolve().parent
HTTP = build_opener(ProxyHandler({}))


def request(port, path):
    with HTTP.open(f"http://127.0.0.1:{port}/{path}", timeout=3) as response:
        return json.load(response)


def wait(check, message):
    deadline = time.monotonic() + 100
    while time.monotonic() < deadline:
        try:
            if check():
                print(message)
                return
        except (OSError, ValueError):
            pass
        time.sleep(2)
    raise RuntimeError("超时 " + message)


def main():
    project = "lpmm-observe-" + secrets.token_hex(6)

    def compose(*args):
        return subprocess.check_output(
            ["docker", "compose", "-p", project, "--env-file", os.devnull, "-f", "compose.yml",
             "-f", "smoke.yml", *args], cwd=ROOT, text=True,
            env={**os.environ, "LPMM_PROM_PORT": "0", "LPMM_ALERT_PORT": "0", "LPMM_GRAFANA_PORT": "0"})

    def port(service, internal):
        host, value = compose("port", service, internal).strip().split(":")
        if host != "127.0.0.1":
            raise ValueError("监控服务必须仅绑定回环地址")
        return int(value)

    try:
        compose("up", "-d")
        prom = port("prometheus", "9090")
        alert = port("alertmanager", "9093")
        grafana = port("grafana", "3000")
        compose("exec", "-T", "prometheus", "promtool", "check", "config", "/etc/prometheus/prometheus.yml")
        compose("exec", "-T", "alertmanager", "amtool", "check-config", "/etc/alertmanager/alertmanager.yml")
        compose("run", "--rm", "--no-deps", "-v", f"{ROOT}:/rules:ro", "--entrypoint",
                "promtool", "prometheus", "test", "rules", "/rules/rules.test.yml")
        query = "api/v1/query?query=lpmm_market_age_seconds"

        def ages(samples):
            return {s["metric"]["venue"]: s["value"][1] for s in samples["data"]["result"]}

        expected = {"binance": "0.25", "bitstamp": "-1", "kraken": "-1"}
        wait(lambda: ages(request(prom, query)) == expected, "Collector → Prometheus 三个场所样本正确")
        wait(lambda: len(request(grafana, "api/dashboards/uid/lpmm")["dashboard"]["panels"]) == 13,
             "Grafana 十三个面板就绪")
        wait(lambda: ages(request(grafana, "api/datasources/proxy/uid/lpmm/" + query)) == expected,
             "Grafana 通过配置的数据源查到相同样本")

        def active():
            return {(a["labels"]["alertname"], a["receivers"][0]["name"]) for a in request(alert, "api/v2/alerts")
                    if a["status"]["state"] == "active"}

        wait(lambda: {("LPManualRequired", "local-critical"), ("LPReconciliationMissing", "local-view")} <= active(),
             "Alertmanager 已按级别接收人工处理和截点过期告警")
        compose("stop", "-t", "1", "fixture")
        wait(lambda: not ages(request(prom, query)) and ("LPCollectorMissing", "local-critical") in active(),
             "停止采样后旧序列失效并触发中断告警")
    finally:
        compose("down", "-v", "-t", "2")


if __name__ == "__main__":
    main()
