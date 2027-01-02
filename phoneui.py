import os
from playwright.sync_api import sync_playwright
def row(route,ts,parts,summary='行程已結束'):
 n=sum(x[1]-x[0]+1 for x in parts)
 version='set-'+str(ts)
 return dict(Route=route,Time=ts,Count=n,Pending=0,Summary=summary,Pack=dict(Version=version,Start=ts,Count=n,DM=False,Parts=[
   dict(Name='C4-'+route+('' if len(parts)==1 else '-%03d-of-%03d'%(i+1,len(parts)))+'.zip',Bytes=size,First=a,Last=b,Count=b-a+1) for i,(a,b,size) in enumerate(parts)]))
with sync_playwright() as p:
 b=p.chromium.launch(executable_path=os.environ.get('CHROMIUM_PATH','/tmp/chromium'),args=['--no-sandbox'])
 t=b.new_page(viewport={'width':390,'height':844},device_scale_factor=2);errors=[];t.on('pageerror',lambda e:errors.append(e));t.set_default_timeout(15000)
 slots={k:dict(ID=k,GB=50,Loop=False,Auto=True,Online=True,Drive=True,Rate=3,TransferRate=10,FixedTransfer=False) for k in ['mac','usb']}
 rows=[row('00000003--3333333333',1798761600,[(0,22,156200000)]),row('00000004--4444444444',1798680000,[(0,46,447005500),(47,72,198400000)]),dict(Route='00000005--5555555555',Time=1798671300,Count=8,Pending=0,Summary='等待合併',Pack=None)]
 rows[0]['Pack'].update(VSM=True,VSMEvents=5,VSMClips=2)
 state=dict(slots=slots,activeBackup=True,speed=dict(Mode='純傳輸',Limit=6,Ceiling=10),recovery=dict(Checked=1,Pending=4,Older=2,Missing=1,Lost=0),active='mac',id='mac',used=1e10,busy=False,trips=rows,reports=[dict(Segment=row['Route']+'--'+str(i),Time=row['Time']) for row in rows for i in range(row['Count'])])
 def serve(r):
  if r.request.url.endswith('/'):return r.fulfill(content_type='text/html',body=open('phone.html').read())
  if r.request.url.endswith('/transport'):
   mode=r.request.post_data_json['Mode']
   if mode:state['pending']=mode
   return r.fulfill(json=dict(Current='normal',Pending=state.get('pending','normal')))
  if r.request.url.endswith('/save'):
   v=r.request.post_data_json;state['active']=state['id']=v['Slot'];slots[v['Slot']].update({k:v[k] for k in ['GB','TransferRate','Rate','FixedTransfer']});return r.fulfill(json={})
  if '/trip/' in r.request.url:
   return r.fulfill(content_type='application/zip',headers={'Content-Disposition':'attachment; filename="'+r.request.url.split('/')[-1]+'"'},body=b'PK')
  if r.request.url.endswith('/merge'):
   assert r.request.post_data==state['id']
   state['trips'][-1]=row(rows[-1]['Route'],rows[-1]['Time'],[(0,7,9543000)],'已備份範圍，未確認最後一段')
   return r.fulfill(json={})
  return r.fulfill(json=state)
 t.route('https://localhost/**',serve);t.goto('https://localhost/');t.wait_for_selector('.get')
 assert 'VSM 5 件 / 2 支側窗短片' in t.locator('article').first.inner_text()
 assert t.locator('article').count()==3 and t.locator('.get:visible').count()==3 and not t.locator('details a:visible').count()
 assert t.locator('.get').nth(2).get_attribute('href').endswith('4444444444-002-of-002.zip')
 t.evaluate("""document.querySelector('header').append('　·　示範資料')""");t.screenshot(path='../mockphone110.png')
 for n in [0,1,2]:
  link=t.locator('.get').nth(n)
  with t.expect_download() as dl: link.click()
  assert dl.value.suggested_filename==link.get_attribute('download')
 t.locator('summary').first.click();assert t.locator('details a:visible').count()==46
 t.click('#merge');t.wait_for_selector('text=新的行程分析包已可下載')
 assert t.locator('details a:visible').count()==46 and t.locator('.get').count()==4
 t.locator('summary').first.click()
 for w in [320,390,430]:
  t.set_viewport_size({'width':w,'height':844});assert t.evaluate('document.documentElement.scrollWidth')==w
 t.select_option('#disk','mac')
 assert '限速 6 / 10 MB/s' in t.inner_text('#recovery')
 t.set_viewport_size({'width':390,'height':844});assert t.locator('#usbRate').bounding_box()['height']>=44;t.locator('section').last.screenshot(path='../mockrates110.png')
 t.select_option('#disk','usb');t.fill('#gb','128');t.select_option('#jetRate','2');t.select_option('#usbRate','17');t.uncheck('#adaptive');t.click('#save');t.wait_for_selector('text=已儲存')
 assert state['active']=='usb' and slots['usb']['GB']==128 and not errors and t.locator('.get').first.get_attribute('href').startswith('/trip/usb/')
 assert slots['usb']['TransferRate']==17 and slots['usb']['Rate']==2 and slots['usb']['FixedTransfer'] and slots['mac']['TransferRate']==10
 t.on('dialog',lambda d:d.accept());t.click('#tx');t.wait_for_selector('text=已儲存，完整重開 C4 後生效');assert state['pending']=='transfer'
 t.click('#normal');t.wait_for_timeout(200);assert state['pending']=='normal' and not errors
 print('PASS mobile UI, single and multipart downloads, controls, 320/390/430 px')
 b.close()
