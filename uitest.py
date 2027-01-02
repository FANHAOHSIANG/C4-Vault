import os
from playwright.sync_api import sync_playwright
import json
with sync_playwright() as p:
 b=p.chromium.launch(executable_path=os.environ.get('CHROMIUM_PATH','/tmp/chromium'),args=['--no-sandbox'])
 for file in ['win/index.html','index.html']:
  page=b.new_page(viewport={'width':1260,'height':950})
  page.set_default_timeout(15000)
  errs=[];calls=[];saved=[];masks=[];prefs=[]
  cfg=dict(Auto=True,Drive=True,Loop=False,GB=128,Kinds=['rlog','road','wide'],Path='C4 Vault',Rate=3,TransferRate=10,FixedTransfer=False)
  summary=dict(Config=cfg,Online=True,Used=13600000000,Message='核對完成',Active=True,Speed=dict(Mode='純傳輸',Limit=6,Ceiling=10,RTTms=23,Adaptive=True),Recovery=dict(Checked=1,Pending=5,Older=2,Missing=0,Lost=0))
  page.on('pageerror',lambda e:errs.append(str(e)))
  def handle(r):
   path=r.request.url.split('/')[-1];calls.append(path)
   if path=='':return r.fulfill(content_type='text/html',body=open(file).read())
   if path=='ai-vsm-frame':
    return r.fulfill(json=dict(Frame=dict(JPEG=jpg,Width=960,Height=480),Segment='test--0',Segments=['test--0'],Mount='disk'))
   if path=='ai-vsm-save':
    masks.append(r.request.post_data_json['AI'])
    return r.fulfill(json=True)
   if path=='ai-settings':
    prefs.append(r.request.post_data_json['AI'])
    return r.fulfill(json=True)
   if path=='options':
    v=r.request.post_data_json['Options'];saved.append(v);cfg.update(v);return r.fulfill(json=summary)
   if path=='vault':return r.fulfill(json=summary)
   state={'Busy':False,'Ready':True,'Location':'C4 Vault','Count':1,'Message':'完成 1 段','Options':dict(RoadReview=True,Device=0,DM=False,VSM=False,Auto=True)}
   if prefs:state['Options'].update(prefs[-1])
   if masks:state['Options']['Windows']=masks[-1]['Windows']
   o={'transport':dict(Current='transfer',Pending='transfer',Network=True,Ready=True),'phone-list':dict(ips=['172.20.10.2'],pair=dict(Address='')),'ai-status':state,'list':dict(ok=True,routes=[]),'vault':dict(Config=dict(Auto=False,Drive=False,Loop=True,GB=50,Kinds=['rlog'],Path='C4 Vault',Rate=3),Online=True,Used=0,Message=''),'progress':dict(Free=60000000000),'login-status':False}.get(path,True)
   r.fulfill(json=o)
  page.route('http://localhost/**',handle);page.goto("http://localhost/")
  page.on('dialog',lambda a:a.accept())
  page.wait_for_selector('#aiset:enabled');page.click('#aiset');page.click('#aiall');page.click('#aimerge');page.click('#aitrips');page.wait_for_timeout(150)
  print(file,errs,calls[-6:])
  assert not errs and {'ai-all','ai-merge','ai-trips'}.issubset(calls)
  if file=='index.html':
   page.wait_for_selector('#transferRate')
   assert page.locator('#adaptive').is_checked()
   assert '限速 6 / 10 MB/s' in page.locator('#rateLive').inner_text()
   assert '舊行程 2 段' in page.locator('#recovery').inner_text()
   page.select_option('#rate',index=3);page.select_option('#transferRate','18');page.uncheck('#adaptive')
   page.click('#commit');page.wait_for_timeout(200)
   assert saved and saved[-1]['Rate']==4 and saved[-1]['TransferRate']==18 and saved[-1]['FixedTransfer']
   page.select_option('#rate',index=2);page.select_option('#transferRate','10');page.check('#adaptive');page.click('#commit');page.wait_for_timeout(200)
   assert saved[-1]['TransferRate']==10 and not saved[-1]['FixedTransfer']
   assert not errs
  jpg=page.evaluate("""()=>{const c=document.createElement('canvas'); c.width=960; c.height=480;
  const ctx=c.getContext('2d');ctx.fillStyle='#52a9ca';ctx.fillRect(0,0,960,480);return c.toDataURL('image/jpeg').split(',')[1]}""")
  page.check('#adm')
  page.click('#v-open')
  canvas=page.locator('#v-canvas')
  canvas.wait_for()
  assert page.is_disabled('#v-mask') and page.is_disabled('#v-save')
  dim=canvas.bounding_box()
  for side,x in [('left',.05),('right',.65),('hide',.12)]:
   page.select_option('#v-side',side)
   for i,j in [(x,.2),(x+(.1 if side=='hide' else .3),.2),(x,.7)]:
    canvas.click(position=dict(x=dim['width']*i,y=dim['height']*j))
  page.click('#v-mask')
  assert page.is_disabled('#v-save')
  assert canvas.evaluate("(c)=>c.getContext('2d').getImageData(480,240,1,1).data[1]")==0
  assert canvas.evaluate("(c)=>c.getContext('2d').getImageData(80,150,1,1).data[1]")>100
  page.check('#v-verified')
  page.click('#v-save')
  page.wait_for_selector('#v-editor',state='hidden')
  assert masks[-1]['Windows']['confirmed'] and masks[-1]['Mount']=='disk' and len(masks[-1]['Windows']['exclude'][0])==3
  assert page.is_checked('#avsm') and not page.is_checked('#adm')
  page.click('#aiset')
  page.wait_for_timeout(120)
  assert prefs[-1]['VSM'] and not prefs[-1]['DM']
  page.check('#adm')
  assert not page.is_checked('#avsm')
  page.check('#avsm')
  assert not page.is_checked('#adm')
  assert not errs,errs
  print(file,'VSM mask preview, save and exclusive options OK')
  page.evaluate("""document.querySelector('header small').append('　·　示範資料')""")
  page.screenshot(path='../'+('mockwin111' if 'win' in file else 'mockmac111')+'.png',full_page=True)
  page.close()
 b.close()
