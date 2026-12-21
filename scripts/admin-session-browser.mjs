// Run through TestAdminSessionBrowser. All credentials belong to the disposable test instance.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
const {chromium} = await import(process.env.PLAYWRIGHT_MODULE);
const {server,token} = JSON.parse(fs.readFileSync(0,'utf8'));
const browser = await chromium.launch({headless:true,executablePath:process.env.CHROME_EXECUTABLE,
  args:[`--host-resolver-rules=MAP admin.e2e.test 127.0.0.1:${new URL(server).port}`,'--no-proxy-server']});
try {
  const context = await browser.newContext({ignoreHTTPSErrors:true,viewport:{width:1180,height:940}});
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const cdp = await context.newCDPSession(page);
  await cdp.send('WebAuthn.enable');
  await cdp.send('WebAuthn.addVirtualAuthenticator',{options:{protocol:'ctap2',transport:'internal',
    hasResidentKey:true,hasUserVerification:true,isUserVerified:true,automaticPresenceSimulation:true}});
  const ceremonies=[],errors=[];
  page.on('pageerror',e=>errors.push(e.message));
  page.on('dialog',d=>d.type()==='prompt'?d.accept('测试备用密钥'):d.accept());
  page.on('request',request=>{
    const url=new URL(request.url());
    if(url.pathname.endsWith('/options')) ceremonies.push(url.pathname);
  });
  const click=selector=>page.locator(selector).click();
  const idle=()=>page.waitForFunction(()=>!state.busy);
  async function capture(name,fullPage=false) {
    const dir=process.env.ADMIN_SESSION_SCREENSHOT_DIR;
    if(dir) await page.screenshot({path:path.join(dir,name+'.png'),fullPage});
  }

  await page.goto('https://admin.e2e.test/setup#token='+token);
  await page.locator('#display-name').fill('测试管理员');
  await click('#setup');
  await click('#logout');
  await click('#login');
  await page.locator('#workspace').waitFor();
  await idle();
  const apps=['health','journal'];
  const picker=page.locator('#app-picker');
  assert.deepEqual(await picker.locator('option').evaluateAll(items=>items.map(item=>item.value)),apps);
  for(const id of apps) {
    if(await picker.inputValue()!==id) await picker.selectOption(id);
    await idle();
    const name='测试体验 '+id;
    await click('#new-offer');
    await page.locator('#offer-form [name=name]').fill(name);
    await click('#offer-form button.primary');
    await page.locator('#confirm-dialog').waitFor();
    assert.ok((await page.locator('#preview').innerText()).includes(name));
    await click('#confirm-create');
    const deactivate=page.locator(`[data-deactivate="test-${id}"]`);
    await deactivate.waitFor();
    await idle();
    assert.equal(await page.locator('#offers article').count(),1);
    assert.equal(await deactivate.getAttribute('data-name'),name);
    await capture('offer-'+id,true);
    await deactivate.click();
    await page.locator('#offers .inactive').waitFor();
    await idle();
    assert.equal(await deactivate.count(),0);
  }
  assert.deepEqual(ceremonies,['/api/v1/auth/setup/options','/api/v1/auth/login/options']);
  await click('#people-tab');
  await click('#invite-user');
  await page.locator('#invite-form [name=displayName]').fill('测试运营');
  await page.locator('#invite-apps input[value=journal]').check();
  const invite=page.locator('#invite-form button.primary');
  assert.equal(await invite.innerText(),'创建邀请');
  await capture('invitation');
  await invite.click();
  await click('#link-dialog button.quiet');
  await click('[data-revoke-invitation]');
  await page.locator('[data-revoke-invitation]').waitFor({state:'detached'});
  await idle();

  await click('#ai-tab');
  await click('[data-prompt-open=voices]');
  const bear='zh_male_xionger_uranus_bigtts',narrator='multi_female_zhixingnv_v3_uranus_bigtts';
  await click('#voice-sync');
  await page.locator('#voice-options input[value="'+bear+'"]').uncheck();
  await page.locator('#voice-options input[value="'+narrator+'"]').check();
  await click('#voice-picker-add');
  await click('#voice-direct');
  await click('#voice-publish');
  await page.locator('#notice').filter({hasText:'音色目录已发布'}).waitFor();
  await click('#voice-sync');
  await page.locator('#voice-picker-add').waitFor();
  assert.deepEqual(await page.locator('#voice-options input:checked').evaluateAll(items=>items.map(i=>i.value)),[bear]);
  assert.equal(await page.locator('#voice-options input[value="'+narrator+'"]').count(),0);
  await page.locator('#voice-picker-search').fill('熊二');
  await page.evaluate(()=>scrollTo(0,0));await capture('add-xionger');
  await click('#voice-picker-add');
  await page.locator('#voice-rows article').nth(1).waitFor();
  assert.equal(await page.locator('#voice-rows article').count(),2);
  await click('#voice-direct');
  await page.locator('#voice-publish').waitFor();
  const publish=page.getByRole('button',{name:'确认发布',exact:true});
  await publish.scrollIntoViewIfNeeded();
  const button=await publish.boundingBox();
  assert.ok(button && button.height>=44 && button.x>=0 && button.x+button.width<=page.viewportSize().width);
  await capture('voices');
  await publish.click();
  await page.locator('#notice').filter({hasText:'音色目录已发布'}).waitFor();
  assert.deepEqual(ceremonies,['/api/v1/auth/setup/options','/api/v1/auth/login/options']);
  await page.evaluate(()=>scrollTo(0,0));await capture('published',true);
  await click('#security-tab');
  await click('#add-passkey');
  const extra=page.locator('#passkeys article').filter({hasText:'测试备用密钥'});
  await extra.waitFor();
  await idle();
  assert.equal(await page.locator('[data-remove-passkey]').count(),2);
  await extra.locator('button').click();
  await page.locator('#login').waitFor();
  assert.equal(await page.evaluate(async()=> (await fetch('/api/v1/session')).status),401);
  assert.deepEqual(ceremonies,['/api/v1/auth/setup/options','/api/v1/auth/login/options','/api/v1/security/passkeys/options']);
  assert.deepEqual(errors,[]);
} finally {
  await browser.close();
}
