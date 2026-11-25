// Run after npm run build. Uses disposable databases and a loopback-only server.
import assert from "node:assert/strict";
import {spawn, spawnSync} from "node:child_process";
import {randomUUID} from "node:crypto";
import {once} from "node:events";
import {mkdtemp, rm} from "node:fs/promises";
import net from "node:net";
import {tmpdir} from "node:os";
import path from "node:path";
import {setTimeout as delay} from "node:timers/promises";
import {chromium} from "playwright-core";

const work = await mkdtemp(path.join(tmpdir(), "navbargo-view-test-"));
const binary = path.join(work, process.platform === "win32" ? "navbargo.exe" : "navbargo");
const samples = 20;

function run(program, args, options = {}) {
  const result = spawnSync(program, args, {encoding:"utf8", windowsHide:true, ...options});
  assert.equal(result.status, 0, result.stderr || String(result.error));
}

function stats(values) {
  const sorted = [...values].sort((a,b) => a-b);
  return {median:(sorted[9]+sorted[10])/2,p95:sorted[Math.ceil(.95*sorted.length)-1]};
}

async function server(size) {
  const probe = net.createServer();
  probe.listen(0, "127.0.0.1");
  await once(probe, "listening");
  const address = "127.0.0.1:" + probe.address().port;
  await new Promise(resolve => probe.close(resolve));
  const origin = "http://" + address;
  const password = randomUUID();
  const env = {...process.env, NAVBARGO_ADDR:address, NAVBARGO_PUBLIC_URL:origin,
    NAVBARGO_LAN_URL:"", NAVBARGO_DATA_DIR:path.join(work,String(size)), NAVBARGO_WEB_DIR:path.resolve("dist/web")};
  run(binary, ["owner","test-owner"], {env,input:password});
  const child = spawn(binary, ["serve"], {env,windowsHide:true,stdio:"ignore"});
  for (let i=0;i<100;i++) {
    if (await fetch(origin+"/healthz").then(r=>r.ok,()=>false)) return {origin,password,child};
    await delay(50);
  }
  child.kill();
  throw new Error("test instance did not start");
}

function fixture(n) {
  const folders = [{id:"r",name:"Root",parent:""},{id:"d",name:"Deep",parent:"r"},{id:"z",name:"Other",parent:""}];
  const bookmarks = ["first","second","third"].map(id=>({id,title:id,url:"https://example.test/"+id,folder:"z"}));
  for(let i=0;i<n;i++) bookmarks.push({id:"b"+i,title:"Item "+i,url:"https://example.test/"+i,folder:"d",note:"备注 needle"});
  return {folders,bookmarks,pins:["first","second","third"]};
}

async function drag(page, source, target, after = true, folder = false) {
  return page.evaluate(({source,target,after,folder})=>{
    const getNode = id => document.querySelector(folder ? `[data-folder-row="${id}"]` : `[data-bookmark="${id}"]`);
    const from=getNode(source), to=getNode(target), bounds=to.getBoundingClientRect();
    const dataTransfer=new DataTransfer();
    from.querySelector(folder ? "button[draggable]" : "a").dispatchEvent(new DragEvent("dragstart",{bubbles:true,dataTransfer}));
    const options={bubbles:true,cancelable:true,dataTransfer,
      clientX:bounds.left + bounds.width*(after ? .8 : .2), clientY:bounds.top+bounds.height*(after === "inside" ? .5 : after ? .9 : .1)};
    to.dispatchEvent(new DragEvent("dragover",options));
    window.dropAt=performance.now();
    to.dispatchEvent(new DragEvent("drop",options));
    from.dispatchEvent(new DragEvent("dragend",{bubbles:true,dataTransfer}));
  },{source,target,after,folder});
}

async function exercise(browser, n) {
  const {origin,password,child}=await server(n);
  let context;
  try {
    context=await browser.newContext({viewport:{width:1280,height:900}});
    const http=context.request;
    const login=await http.post(origin+"/login",{headers:{Origin:origin},form:{name:"test-owner",password}});
    assert.equal(login.status(),200);
    const {csrf}=await (await http.get(origin+"/api/session")).json();
    const headers={Origin:origin,"X-CSRF-Token":csrf};
    const seed=await http.put(origin+"/api/library",{headers,data:{revision:0,library:fixture(n)}});
    assert.equal(seed.status(),200);
    const page=await context.newPage();
    page.setDefaultTimeout(6000);
    const errors=[], reads=[], writes=[];
    page.on("pageerror",err=>errors.push(err.message));
    page.on("request",r=>{
      const u=new URL(r.url());
      if(u.pathname.startsWith("/api/")) reads.push(u);
      if(u.pathname==="/api/command") writes.push(r.postData());
    });
    await page.addInitScript(()=>{
      const observe=new MutationObserver(()=>{
        const pins=document.querySelectorAll('[data-order-scope="pins"]');
        if (pins.length && window.firstUsable===undefined && pins[0].querySelector("a[href]").getBoundingClientRect().width>0) window.firstUsable=performance.now();
        if (window.expectedFirst && pins[0]?.dataset.bookmark===window.expectedFirst && window.visibleAt===undefined) window.visibleAt=performance.now();
        if (window.visibleAt!==undefined && !saving && document.querySelector("#toast")?.textContent==="常用顺序已更新" && window.confirmedAt===undefined) window.confirmedAt=performance.now();
      });
      observe.observe(document,{subtree:true,childList:true,attributes:true,characterData:true});
    });
    const loadTimes=[],visibleTimes=[],confirmTimes=[], wire={};
    const legacy=await http.get(origin+"/api/library");
    const snapshot=await legacy.json();
    snapshot.library.pins.reverse();
    wire.legacyHome=(await legacy.body()).length;
    wire.legacyPinSubmit=Buffer.byteLength(JSON.stringify(snapshot));
    for(let i=0;i<samples;i++) {
      if(i) await page.reload();
      else await page.goto(origin+"/#home");
      await page.waitForFunction(()=>window.firstUsable!==undefined);
      const order=await page.locator('[data-order-scope="pins"]').evaluateAll(nodes=>nodes.map(e=>e.dataset.bookmark));
      loadTimes.push(await page.evaluate(()=>window.firstUsable));
      await page.evaluate(expected=>{window.expectedFirst=expected;window.visibleAt=undefined;window.confirmedAt=undefined;window.untouched=document.querySelector('[data-bookmark="third"]');},order[1]);
      const response=page.waitForResponse(r=>new URL(r.url()).pathname==="/api/command");
      await drag(page,order[0],order[1]);
      const ack=await response;
      assert.equal(ack.status(),200);
      if(i===0) wire.pin=[Buffer.byteLength(writes.at(-1)),(await ack.body()).length];
      await page.waitForFunction(()=>window.confirmedAt!==undefined);
      const data=await page.evaluate(()=>[window.visibleAt-window.dropAt,window.confirmedAt-window.dropAt,window.untouched===document.querySelector('[data-bookmark="third"]')]);
      assert.equal(data[2],true);
      visibleTimes.push(data[0]);confirmTimes.push(data[1]);
    }
    const homepage=await http.get(origin+"/api/view?route=home");
    wire.home=(await homepage.body()).length;
    // Delay the real write and prove the new position appears before HTTP confirmation.
    const before=await page.locator('[data-order-scope="pins"]').evaluateAll(nodes=>nodes.map(e=>e.dataset.bookmark));
    let release;
    const gate=new Promise(resolve=>{release=resolve});
    await page.route("**/api/command",async route=>{await gate;await route.continue()},{times:1});
    await drag(page,before[0],before[1]);
    await page.waitForFunction(id=>document.querySelector("[data-bookmark]").dataset.bookmark===id,before[1]);
    assert.equal(await page.evaluate(()=>saving),true);
    release();await page.waitForFunction(()=>!saving);
    // Definite failure rolls back without replacing an unrelated card.
    await page.route("**/api/command",r=>r.fulfill({status:422,json:{message:"test rejection"}}),{times:1});
    await drag(page,before[1],before[0]);
    await page.waitForFunction(()=>!saving && document.querySelector("#toast").textContent==="test rejection");
    assert.equal(await page.locator("[data-bookmark]").first().getAttribute("data-bookmark"),before[1]);
    await page.evaluate(()=>{window.kept=document.querySelector("[data-bookmark]")});
    await page.locator('[data-toggle-folder="r"]').click();
    assert.equal(await page.locator('[data-folder-row="d"]').count(),0);
    assert.equal(await page.evaluate(()=>window.kept===document.querySelector("[data-bookmark]")),true);
    await page.locator('[data-toggle-folder="r"]').click();
    const folderAck=page.waitForResponse(r=>r.url().endsWith("/api/command"));
    await drag(page,"r","z",true,true);
    const folderResponse=await folderAck;assert.equal(folderResponse.status(),200);
    wire.folder=[Buffer.byteLength(writes.at(-1)),(await folderResponse.body()).length];
    await page.waitForFunction(()=>!saving);
    assert.ok(reads.every(u=>u.pathname!=="/api/library"));
    reads.length=0;
    await page.goto(origin+"/collection#d");
    await page.waitForSelector('[data-bookmark="b0"]');
    assert.equal(reads.find(u=>u.pathname==="/api/view").searchParams.get("route"),"d");
    assert.equal(await page.locator("[data-bookmark]").count(),48);
    const itemAck=page.waitForResponse(r=>r.url().endsWith("/api/command"));
    await drag(page,"b0","b1");
    const itemResponse=await itemAck;assert.equal(itemResponse.status(),200);
    wire.bookmark=[Buffer.byteLength(writes.at(-1)),(await itemResponse.body()).length];
    await page.waitForFunction(()=>!saving);
    await page.locator('[data-command="select-mode"]').click();
    await page.locator('[data-command="select-all"]').click();
    await page.waitForFunction(n=>selected.size===n,n);
    await page.locator('[data-command="next-page"]').click();
    await page.waitForSelector('[data-bookmark="b48"]');
    assert.equal(await page.locator('input[data-select]:checked').count(),48);
    await page.locator("#search").fill("needle");
    await page.waitForFunction(()=>document.querySelector("#view h1")?.textContent==="搜索结果");
    assert.equal(await page.locator("#suggestions [role=option]").count(),8);
    assert.equal(await page.locator("[data-bookmark]").count(),48);
    await page.locator("#refresh").click();
    await page.waitForFunction(()=>document.querySelector("#toast").textContent==="书签已刷新");
    assert.equal(await page.locator("#search").inputValue(),"needle");
    // An older search response cannot replace the user's newer query.
    let releaseSearch;
    const searchGate=new Promise(resolve=>{releaseSearch=resolve});
    await page.route("**/api/view?**",async route=>{
      if(new URL(route.request().url()).searchParams.get("q")==="Item 42") await searchGate;
      await route.continue();
    });
    const issued=page.waitForRequest(r=>new URL(r.url()).searchParams.get("q")==="Item 42");
    await page.locator("#search").fill("Item 42");await issued;
    await page.locator("#search").fill("third");
    await page.waitForSelector('[data-bookmark="third"]');
    const staleReply=page.waitForResponse(r=>new URL(r.url()).searchParams.get("q")==="Item 42");
    releaseSearch();await staleReply;
    assert.equal(await page.locator("[data-bookmark]").count(),1);
    await page.unroute("**/api/view?**");

    // Use the keyboard-accessible controls with reduced animation.
    await page.emulateMedia({reducedMotion:"reduce"});
    await page.locator('#nav a[href="#home"]').click();
    await page.waitForSelector('[data-order-scope="pins"]');
    const first=await page.locator("[data-bookmark]").first().getAttribute("data-bookmark");
    await page.locator(`[data-pin-menu="${first}"]`).focus();
    await page.keyboard.press("Enter");
    await page.locator('[data-command="pin-down"]').focus();
    await page.keyboard.press("Enter");
    await page.waitForFunction(id=>!saving && document.activeElement?.dataset.pinMenu===id,first);
    assert.equal(await page.locator("[data-bookmark]").nth(1).getAttribute("data-bookmark"),first);
    assert.equal(await page.evaluate(()=>view.getAnimations({subtree:true}).filter(a=>a instanceof Animation && a.effect?.target?.matches("[data-bookmark]")).length),0);

    // Commit the request, then lose its response. Reconcile without replaying it.
    const lostWrites=writes.length;
    const order=await page.locator("[data-bookmark]").evaluateAll(nodes=>nodes.map(el=>el.dataset.bookmark));
    await page.route("**/api/command",async route=>{
      const committed=await route.fetch();assert.equal(committed.status(),200);
      await route.abort("failed");
    },{times:1});
    await drag(page,order[0],order[1]);
    await page.waitForFunction(()=>!saving && document.querySelector("#toast").textContent.includes("无法连接"));
    assert.equal(writes.length,lostWrites+1);
    assert.equal(await page.locator("[data-bookmark]").first().getAttribute("data-bookmark"),order[1]);
    const external=await http.post(origin+"/api/command",{headers,data:{kind:"create-folder",folder:{id:"external",name:"External",parent:""},revision:await page.evaluate(()=>revision)}});
    assert.equal(external.status(),200);
    await drag(page,order[1],order[0]);
    await page.waitForSelector('[data-folder-row="external"]');
    assert.equal(await page.locator("[data-bookmark]").first().getAttribute("data-bookmark"),order[1]);

    // Operate on a selection larger than the rendered page, including URL copying.
    await page.locator('#folder-nav a[href="#d"]').click();
    await page.waitForSelector('[data-bookmark="b0"]');
    await page.locator('[data-command="select-mode"]').click();
    await page.locator('[data-command="select-all"]').click();
    await page.waitForFunction(n=>selected.size===n,n);
    await page.evaluate(()=>Object.defineProperty(navigator,"clipboard",{value:{writeText:async text=>{window.copied=text}}}));
    await page.locator('[data-command="batch-copy"]').click();
    await page.waitForFunction(()=>typeof window.copied==="string");
    assert.equal(await page.evaluate(()=>window.copied.split("\n").length),n);
    await page.locator('[data-command="batch-move"]').click();
    await page.locator('select[name="folder"]').selectOption("external");
    await page.locator('#bookmark-form button[type="submit"]').click();
    await page.waitForFunction(()=>!dialog.open && pageData.bookmarkCount===0);
    await page.locator('#folder-nav a[href="#external"]').click();
    await page.waitForFunction(n=>pageData.bookmarkCount===n,n);
    await page.locator('[data-command="select-mode"]').click();
    await page.locator('[data-command="select-all"]').click();
    await page.waitForFunction(n=>selected.size===n,n);
    await page.locator('[data-command="batch-delete"]').click();
    await page.locator('#bookmark-form button[type="submit"]').click();
    await page.waitForFunction(()=>!dialog.open && pageData.total===3);

    // A directory subtree moves across parents without losing its descendants.
    await page.locator("#nav a[href='#home']").click();
    await page.waitForSelector('[data-order-scope="pins"]');
    await drag(page,"r","external","inside",true);
    await page.waitForFunction(()=>!saving && findFolder("r").parent==="external");
    await page.reload();
    await page.waitForSelector('[data-folder-row="d"][data-depth="2"]');

    // Both import modes and exports exercise the same server used by the UI.
    const html='<DL><DT><H3>Other</H3><DL><DT><A HREF="https://example.test/first">existing</A><DT><A HREF="https://new.example/">from file</A></DL></DL>';
    for (const mode of ["append","overwrite"]) {
      await page.locator("#transfer-open").click();
      await page.locator('input[name="file"]').setInputFiles({name:"bookmarks.html",mimeType:"text/html",buffer:Buffer.from(html)});
      await page.locator(`[name="importMode"][value="${mode}"]`).check();
      await page.locator('#bookmark-form button[type="submit"]').click();
      await page.waitForFunction(()=>!dialog.open && location.hash==="#all" && currentPage()==="all" && !saving);
      const total=mode==="append"?4:2;
      await page.waitForFunction(expected=>pageData.total===expected,total);
      for (const format of ["standard","display"]) {
        const exported=await http.get(origin+"/api/library/export?format="+format);
        const body=await exported.text();
        assert.ok(body.includes("https://new.example/") && body.includes("https://example.test/first"));
        assert.equal(body.includes("https://example.test/third"),mode==="append");
      }
    }
    await page.locator("#add").click();
    await page.locator('input[name="url"]').fill("https://editor.example/");
    await page.locator('input[name="title"]').fill("Editor original");
    await page.locator('input[name="pinned"]').check();
    await page.locator('#bookmark-form button[type="submit"]').click();
    await page.waitForFunction(()=>!dialog.open && pageData.total===3);
    const editorID=await page.locator('article[data-bookmark]').filter({hasText:"Editor original"}).getAttribute("data-bookmark");
    await page.locator(`[data-edit="${editorID}"]`).click();
    await page.locator('input[name="title"]').fill("Editor changed");
    await page.locator('textarea[name="note"]').fill("Only in the note");
    await page.locator('select[name="folder"]').selectOption({label:"Other"});
    await page.locator('#bookmark-form button[type="submit"]').click();
    await page.waitForFunction(()=>!dialog.open);
    await page.locator('#nav a[href="#home"]').click();
    await page.waitForSelector(`[data-pin-menu="${editorID}"]`);
    assert.equal(await page.locator(`[data-bookmark="${editorID}"] .tile-title`).innerText(),"Editor changed");
    await page.locator(`[data-pin-menu="${editorID}"]`).click();
    await page.locator('[data-command="unpin"]').click();
    await page.waitForFunction(()=>!saving && pageData.pins.length===0);
    assert.ok(reads.every(u=>u.pathname!=="/api/library"));
    assert.deepEqual(errors,[]);
    return {unrelated:n,samples,wire,firstUsableMs:stats(loadTimes),dropVisibleMs:stats(visibleTimes),dropConfirmedMs:stats(confirmTimes)};
  } finally {
    if(context) await context.close();
    const stopped=once(child,"exit");child.kill();await stopped;
  }
}

let browser;
try {
  run("go",["build","-o",binary,"./cmd/navbargo"]);
  browser=await chromium.launch(process.env.NAVBARGO_TEST_BROWSER ? {executablePath:process.env.NAVBARGO_TEST_BROWSER} : {});
  const small=await exercise(browser,100), large=await exercise(browser,5000);
  for(const key of ["pin","folder","bookmark"]) assert.deepEqual(large.wire[key],small.wire[key]);
  assert.ok(large.wire.home-small.wire.home<=8);
  console.log(JSON.stringify({browser:browser.version(),small,large},null,2));
} finally {
  if(browser) await browser.close();
  await rm(work,{recursive:true,force:true,maxRetries:3});
}
