// Run from the repository root with playwright-core and Chrome installed.
const assert = require("node:assert/strict");
const { chromium } = require("playwright-core");

async function main() {
  const browser = await chromium.launch(process.env.CHROME_BIN
    ? { executablePath: process.env.CHROME_BIN } : { channel: "chrome" });
  try {
    const page = await browser.newPage();
    page.setDefaultTimeout(60000);
    const errors = [];
    page.on("pageerror", err => errors.push(err.message));
    const services = [[8080, "tcp"], [9090, "tcp"], [9090, "udp"]].map(([listen_port, protocol]) => ({
      name: "web", listen_port, protocol, target: "127.0.0.1:80", enabled: true,
    }));
    const state = { settings: {mode: "server", language: "en"}, services: [...services], peers: [] };
    const writes = [];
    await page.route("**/*", route => {
      const req = route.request();
      const path = new URL(req.url()).pathname;
      if (path === "/" || /^\/[a-z0-9-]+\.(js|css)$/.test(path)) {
        return route.fulfill({path: "desktop/app/ui" + (path === "/" ? "/index.html" : path)});
      }
      if (path === "/api/lock" && req.method() === "POST") return route.fulfill({json: {locked: true}});
      if (path === "/api/lock/status") return route.fulfill({json: {locked: false}});
      if (path === "/api/state") return route.fulfill({json: state});
      if (req.method() === "POST" && path === "/api/services") {
        const rule = req.postDataJSON();
        writes.push(rule);
        state.services[1] = rule;
        return route.fulfill({json: {state}});
      }
      if (req.method() === "DELETE") {
        writes.push(path);
        state.services.pop();
        return route.fulfill({json: {state}});
      }
      if (req.method() !== "GET") writes.push(path);
      return route.fulfill({status: 404});
    });
    await page.goto("http://localhost/", {waitUntil: "domcontentloaded"});
    await page.evaluate(() => window.__easyTailcatRefresh());
    await page.locator("#btn-open-settings").click();
    assert.equal(await page.evaluate(() => Array.from(document.styleSheets).filter(s => s.href && s.cssRules.length).length), 8);
    await page.locator("#btn-applock-setup").click();
    await page.locator("#applock-new-pin").fill("1234");
    await page.locator("#applock-confirm-pin").fill("1235");
    await page.locator("#btn-applock-submit").click();
    await page.locator("#applock-error").waitFor({state: "visible"});
    await page.locator("#btn-applock-cancel").click();
    assert.equal(await page.locator("#applock-new-pin").inputValue(), "");
    const ports = page.locator("#srv-ports-disclosure");
    if (!await ports.evaluate(el => el.open)) await ports.locator("summary").click();
    await page.locator(".js-svc-toggle + .switch-track").nth(1).click();
    await page.waitForSelector(".js-svc-toggle:not(:checked)", {state: "attached"});
    await page.locator(".js-svc-del").nth(2).click();
    await page.waitForFunction(() => document.querySelectorAll(".js-svc-del").length === 2);
    assert.deepEqual(writes, [{...services[1], enabled: false}, "/api/services/9090/udp"]);
    const rc = page.locator("#sw-remote-control");
    await rc.evaluate(el => el.click());
    await page.locator("#modal-confirm-remote-control").waitFor({state: "visible"});
    assert.equal(await page.evaluate(() => window.__easyTailcatHandleBack()), true);
    await page.locator("#modal-confirm-remote-control").waitFor({state: "hidden"});
    assert.equal(await rc.isChecked(), false);
    await page.locator("#btn-accept-rc-confirm").evaluate(el => el.click());
    await page.evaluate(() => window.__easyTailcatHandleBack());

    state.pairing = {status: "waiting", code: "10-test-code"};
    await page.evaluate(() => window.__easyTailcatRefresh());
    await page.locator("#btn-host-pair").evaluate(el => el.click());
    assert.equal(await page.locator("#host-pair-code").textContent(), state.pairing.code);
    await page.locator("#btn-close-host-pair").click();

    state.settings.mode = "client";
    state.peers = [{name: "tablet", policy: {enabled: true}}];
    await page.evaluate(() => window.__easyTailcatRefresh());
    assert.equal(await page.locator("#client-devices-list .device-name").textContent(), "tablet");
    assert.deepEqual(writes, [{...services[1], enabled: false}, "/api/services/9090/udp"]);
    for (const [language, htmlLang] of [["zh-TW", "zh-Hant"], ["zh-CN", "zh-Hans"], ["en", "en"]]) {
      state.settings.language = language;
      await page.evaluate(() => window.__easyTailcatRefresh());
      assert.equal(await page.locator("html").getAttribute("lang"), htmlLang);
      const missing = await page.evaluate(() => {
        const labels = [...document.querySelectorAll("[data-i18n]")];
        return labels.filter(el => el.textContent === el.dataset.i18n).map(el => el.dataset.i18n);
      });
      assert.deepEqual(missing, []);
    }

    // Locking must discard an unconfirmed grant, even if the hidden button fires.
    state.settings.mode = "server";
    state.app_lock_enabled = true;
    await page.evaluate(() => window.__easyTailcatRefresh());
    await page.locator("#btn-open-settings").click();
    await rc.evaluate(el => el.click());
    await page.locator("#modal-confirm-remote-control").waitFor({state: "visible"});
    await page.evaluate(() => window.__easyTailcatLock());
    await page.locator("#lock-screen").waitFor({state: "visible"});
    await page.locator("#btn-accept-rc-confirm").evaluate(el => el.click());
    assert.deepEqual(writes, [{...services[1], enabled: false}, "/api/services/9090/udp"]);
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
}
main().catch(err => { console.error(err); process.exitCode = 1; });
