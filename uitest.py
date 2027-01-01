import os
from playwright.sync_api import sync_playwright
import json
with sync_playwright() as p:
 b=p.chromium.launch(executable_path=os.environ.get('CHROMIUM_PATH','/tmp/chromium'),args=['--no-sandbox'])
 for file in ['win/index.html','index.html']:
  page=b.new_page(viewport={'width':1260,'height':950})
  page.set_default_timeout(15000)
  errs=[];calls=[];saved=[]
  cfg=dict(Auto=True,Drive=True,Loop=False,GB=128,Kinds=['rlog','road','wide'],Path='C4 Vault',Rate=3,TransferRate=10,FixedTransfer=False)
  summary=dict(Config=cfg,Online=True,Used=13600000000,Message='核對完成',Active=True,Speed=dict(Mode='純傳輸',Limit=6,Ceiling=10,RTTms=23,Adaptive=True),Recovery=dict(Checked=1,Pending=5,Older=2,Missing=0,Lost=0))
  page.on('pageerror',lambda e:errs.append(str(e)))
  def handle(r):
   path=r.request.url.split('/')[-1];calls.append(path)
   if path=='':return r.fulfill(content_type='text/html',body=open(file).read())
   if path=='options':
    v=r.request.post_data_json['Options'];saved.append(v);cfg.update(v);return r.fulfill(json=summary)
   if path=='vault':return r.fulfill(json=summary)
   state={'Busy':False,'Ready':True,'Location':'C4 Vault','Count':1,'Message':'完成 1 段','Options':dict(RoadReview=True,Device=0,DM=False,Auto=True)}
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
  page.evaluate("""document.querySelector('header small').append('　·　示範資料')""")
  page.screenshot(path='../'+('mockwin110' if 'win' in file else 'mockmac110')+'.png',full_page=True)
  page.close()
 b.close()
