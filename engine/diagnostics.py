"""Read-only time alignment. No locations, destinations or device identifiers exported."""
import math,html,statistics,re
from collections import Counter
def capture(d,e,t,w):
 def add(key,*a):d[key].append((t,*a))
 if w=='procLog':
  for c in e.procLog.cpuTimes:
   add('cpu',int(c.cpuNum),float(c.user+c.nice+c.system+c.irq+c.softirq),float(c.idle),float(c.iowait))
  for q in e.procLog.procs:
   if q.pid>0 and q.name:
    name=q.name[:48]
    if name.startswith(('python','openpilot.')):
     for arg in q.cmdline:
      if re.fullmatch(r'openpilot(?:\.[A-Za-z0-9_]+){2,9}',arg):
       name=arg[:96];break
    add('proc',int(q.pid),float(q.startTime),name,float(q.cpuUser+q.cpuSystem),int(q.memRss))
 elif w=='carrotMan':
  c=e.carrotMan;p=c.preDiag
  add('junction',c.externalRouteActive,c.xTurnInfo,c.vehicleNaviJunctionType,c.vehicleNaviJunctionSide,c.vehicleNaviJunctionDistance,c.vehicleNaviCurveIsRamp,c.vehicleNaviCurveCurrentSpeed)
  if p.v==1:
   def val(field,scale=1):
    n=getattr(p,field)
    return '' if n==65535 else n/scale
   add('decision',p.source[:32],p.reason[:80],p.selected[:32],p.enabled,p.mode,p.longState,
       *[val(s) for s in 'distanceM routeM targetKph proposalKph mainKph capKph desiredKph'.split()],
       val('lateralDm',10),val('gpsAccDm',10),val('gpsAgeMs'),val('headingDeg'),val('count'),
       *[val(s,100) for s in ['gapBp','limitBp','latchedGapBp']])
 elif w=='carrotNavi':
  c=e.carrotNavi;n=c.navigationStatus
  if n.meta.present:add('routeStatus',c.connected,n.guidanceActive,n.offRoute,n.routePresent)
 elif w in ('gpsLocation','gpsLocationExternal'):
  g=getattr(e,w);add(w,g.hasFix,g.horizontalAccuracy,g.speed*3.6)
 elif w=='deviceState':
  c=e.deviceState;cpu=list(c.cpuUsagePercent)
  add('health',c.memoryUsagePercent,statistics.mean(cpu) if cpu else '',c.gpuUsagePercent,c.maxTempC,c.freeSpacePercent,str(c.thermalStatus))
 elif w=='modelV2':
  c=e.modelV2;add('frames',c.frameId,c.modelExecutionTime*1000,c.frameDropPerc,c.parallaxHead[:32])
 elif w=='onroadEvents':add('alerts',','.join(str(x.name) for x in e.onroadEvents))
 elif w=='carState' and e.carState.canValid:
  c=e.carState;add('driver',c.gasPressed,c.brakePressed,c.cruiseState.available,c.cruiseState.enabled,c.steeringTorque,c.steeringTorqueEps,c.stockAeb,c.stockFcw,c.stockFcaFaultConfirmed,c.steerFaultTemporary,c.steerFaultPermanent,c.leftBlinker,c.rightBlinker)
 elif w=='controlsState':
  c=e.controlsState;add('steer',str(c.steeringTargetSource),c.activeLaneLine,c.desiredCurvature,c.curvature,c.modelCurveCenteringDelta)
 elif w=='carControl':
  c=e.carControl;add('cmd',c.latActive,c.longActive,c.actuators.torque,c.actuators.accel)
 elif w=='radarState':
  r=e.radarState;l=r.leadOne
  add('lead',l.status,l.radar if l.status else '',l.dRel if l.status else '',l.vRel if l.status else '',r.leadCutInRisk.status)
 elif w=='longitudinalPlan':
  p=e.longitudinalPlan;add('plan',str(p.longitudinalPlanSource),p.aTarget,p.shouldStop,p.fcw,p.tFollow,p.desiredDistance,p.trafficState)
def write(d,base,out,events,tab,nearest):
 def clean(a):return [round(x,7) if isinstance(x,float) and math.isfinite(x) else x for x in a]
 def dump(file,header,rows):
  assert all(len(x)==len(header.split()) for x in rows),file
  tab(out/(file+'.csv'),header,rows)
 def stats(rows,i,op=max):
  a=[x[i] for x in rows if isinstance(x[i],(float,int)) and math.isfinite(x[i])]
  return str(round(op(a),2)) if a else '—'
 def freq(seq):
  return '、'.join(html.escape(str(k))+' × '+str(v) for k,v in Counter(seq).most_common(8) if k) or '無資料'
 def at(key,n,age=.15):
  sample=nearest(d[key],t,age)
  return sample[1:] if sample else ('',)*n
 def sec(t):return round(t-base,4)
 def section(title,content):return '<section><h2>'+title+'</h2>'+content+'</section>'
 dec=[];over=0;last=None
 for row in d['decision']:
  t=row[0];car=at('car',11,.1);cmd=at('cmd',4);nav=at('nav',10)
  gap,limit=row[-3:-1];exceed=gap>limit if '' not in (gap,limit) else ''
  over+=bool(exceed)
  if exceed and (not last or t-last>1):events.append((t,'PRE 速差高於記錄門檻'))
  if exceed:last=t
  dec.append(clean([sec(t),*row[1:],exceed,car[0],car[2],cmd[1],cmd[3],nav[4],nav[6]]))
 dump('pre-decision','s source reason selected enabled mode longState distanceM routeM targetKph proposalKph mainKph capKph desiredKph lateralM gpsAccM gpsAgeMs headingDeg count gapPct limitPct latchedGapPct overLimit actualKph actualAccel longActive cmdAccel hudSource hudTarget',dec)
 h=section('出口預減速 · PRE',f'完整決策 {len(dec)} 筆，速差超過當時門檻 {over} 筆。原因代碼與筆數　{freq(r[2] for r in dec)}。<p>pre-decision.csv 對照連續計數、提案、採用來源、GPS 與縱向命令。沒有決策紀錄就無法判定未觸發原因。超限筆數並非出口數。</p>')
 motion=[];route=[];warn=Counter();prev={};drops=Counter();prior=None
 def flag(name,active):
  if active and not prev.get(name):events.append((t,name));warn[name]+=1
  prev[name]=active
 for car in d['car']:
  t=car[0]
  if motion and sec(t)-motion[-1][0]<.095:continue
  if prior and t-prior>.25:prev.clear()
  prior=t
  v=car[1]/3.6;u=at('cmd',4);a=at('driver',13);s=at('steer',5);l=at('lead',5);p=at('plan',7);alert=at('alerts',1,.6)
  dist,vr=l[2:4];ttc=dist/-vr if dist!='' and dist>0 and vr<-.5 else '';gap=dist/v if dist!='' and dist>0 and v>2 else ''
  for name,x in [('原廠 AEB 訊號',a[6]),('原廠 FCW 訊號',a[7]),('FCA 故障旗標',a[8]),('EPS 故障旗標',a[9] or a[10]),('規劃器 FCW',p[3]),('切入風險旗標',l[4]),('前車等速外推低於 2 秒',ttc!='' and ttc<2 and v>3)]:
   flag(name,x)
  for name,x in [('橫控',u[0]),('長控',u[1]),('巡航',a[3])]:
   if prev.get(name) and x is False:events.append((t,name+'退出'));drops[name]+=1
   prev[name]=x
  err=(s[2]-s[3])*v*v if s[2]!='' and u[0] else ''
  motion.append(clean([sec(t),car[1],car[2],car[3],car[5],*u,*s,err,*a,*l,gap,ttc,*p,*alert]))
  j=at('junction',7,.35);n=at('routeStatus',4,.6);nav=at('nav',10,.35)
  g=at('gpsLocationExternal',3,.65);src='external'
  if not g[0]:
   alt=at('gpsLocation',3,.65)
   if alt[0] or g[0]=='':g=alt;src='internal' if g[0]!='' else ''
  if not g[0]:g=(g[0],'','')
  flag('導航偏離路線旗標',n[2])
  route.append(clean([sec(t),*j,*n,src,*g,car[1],*nav,*at('noo',6)]))
 dump('motion','s kph wheelDeg accel hands lat long torqueCmd accelCmd source lane desiredCurvature curvature correction latAccelErrorProxy gas brake cruiseAvailable cruiseEnabled driverTorque epsTorque stockAeb stockFcw stockFcaFault epsTemp epsPermanent leftSignal rightSignal lead radar distanceM relMS cutIn gapS ttcS planner targetAccel stop planFcw followS desiredM trafficState alerts',motion)
 dump('navigation','s externalRoute turnInfo junctionType side junctionM ramp curveKph connected guidance offRoute routePresent gps fix accuracyM gpsKph carKph desiredSource desiredKph atcType atcKph preSource preDistance preTarget progress turnDistance vTurn nooPresent applied before after paraBefore paraAfter',route)
 h+=section('導航與定位',f'導航狀態 {len(d["routeStatus"])} 筆，GPS 原始樣本 {len(d["gpsLocation"])+len(d["gpsLocationExternal"])} 筆。其中 hasFix 為真的原始樣本 {sum(bool(x[1]) for k in ("gpsLocation","gpsLocationExternal") for x in d[k])} 筆。有效定位的最大水平誤差估計 {stats([r for r in route if r[13]],14)} m。navigation.csv 可對照匝道、轉向、ATC 與 NOO。C4 定位與手機導航可能來自不同來源。未輸出座標，無法單靠精度判定地圖偏移。')
 h+=section('方向盤與巡航',f'轉向來源（約 10 Hz）　{freq(r[9] for r in motion)}。橫控中目標與估計曲率差乘車速平方，絕對值中位數 {stats([[abs(r[14])] for r in motion if r[14]!=""],0,statistics.median)} m/s²。此值不能直接歸因於 Lat2V。<p>觀察到橫控退出 {drops["橫控"]} 次、長控退出 {drops["長控"]} 次、巡航退出 {drops["巡航"]} 次。motion.csv 可對照踏板、方向盤施力、命令和鄰近警示。退出可能是正常操作。</p>')
 h+=section('前車與原廠警示',f'前車有效樣本 {sum(bool(r[28]) for r in motion)} 筆。最短跟車時距 {stats(motion,33,min)} 秒，最短等速接近時間 {stats(motion,34,min)} 秒。僅於距離為正且接近速度超過 0.5 m/s 時計算後者。<p>旗標及候選起點　{freq(warn.elements()) if warn else "未觀察到"}。未記錄警示無法證明原廠功能可用或停用。短暫旗標可能在取樣間隔內遺漏。</p>')
 health=d['health'];frames=d['frames'];gaps=[]
 for left,right in zip(frames,frames[1:]):
  if right[0]-left[0]>.1:
   gaps.append(right[0]);events.append((right[0],'模型訊息間隔超過 100 ms'))
 for t,*vals in health:
  flag('C4 記憶體達 90%',vals[0]>=90)
 dump('device','s memoryPct meanCpuPct gpuPct maxTempC freePct thermal', [clean([sec(r[0]),*r[1:]]) for r in health])
 dump('model-stream','s frame executionMs dropRaw parallaxHead intervalMs',[clean([sec(r[0]),*r[1:],(r[0]-frames[i-1][0])*1000 if i else '']) for i,r in enumerate(frames)])
 h+=section('C4 負載與模型訊息',f'C4 狀態 {len(health)} 筆。記憶體峰值 {stats(health,1)} %，各核心平均使用率峰值 {stats(health,2)} %，最高溫 {stats(health,4)} °C。模型訊息 {len(frames)} 筆，間隔大於 100 ms 共 {len(gaps)} 次。<p>device.csv 和 model-stream.csv 記錄的是 C4 端指標，間隔也可能受日誌缺漏影響。無法代表 M4 的 CPU 或神經引擎負載。</p>')
 cpu={};prevCPU={};prevProc={};procs={}
 for t,n,b,idle,wait in d['cpu']:
  if n in prevCPU:
   ob,oi,ow=prevCPU[n];db,di,dw=b-ob,idle-oi,wait-ow
   if min(db,di,dw)>=0 and db+di+dw>0:
    v=cpu.setdefault(n,[0.,0.,0.]);v[0]+=db;v[1]+=di;v[2]+=dw
  prevCPU[n]=b,idle,wait
 for t,pid,start,name,total,rss in d['proc']:
  key=(pid,start,name)
  if key in prevProc:
   ot,oc=prevProc[key]
   if t>ot and total>=oc:
    v=procs.setdefault(key,[0.,0.,0]);v[0]+=t-ot;v[1]+=total-oc;v[2]=max(v[2],rss)
  prevProc[key]=t,total
 load=sorted([(round(100*c/dt,2),name,pid,round(dt,2),round(rss/1048576,1)) for (pid,_,name),(dt,c,rss) in procs.items()],reverse=True)
 dump('process-load','cpuPctOneCore name pid observedSec peakRssMiB',load)
 dump('core-load','core busyPct waitPct totalSec',[(n,round(100*v[0]/sum(v),2),round(100*v[2]/sum(v),2),round(sum(v),2)) for n,v in sorted(cpu.items())])
 avg=round(100*sum(v[0] for v in cpu.values())/sum(sum(v) for v in cpu.values()),2) if cpu else '—'
 top='、'.join(html.escape(n)+' '+str(u)+'%' for u,n,*_ in load[:6]) or '無可比較樣本'
 h+=section('效能基準 · openpilot-optimized 評估',f'procLog 有效核心 {len(cpu)} 個，按累積時間加權的忙碌比例 {avg}%（I/O 等待另計）。<p>程序平均 CPU 用量前六名　{top}。單核心滿載為 100%。process-load.csv 和 core-load.csv 用於同條件前後比較。未執行 Rust 移植版，無法由單段推估改善幅度。</p>')
 missing=[]
 if not dec:missing.append('缺 PRE 決策，無法還原速差保護原因')
 if not any(r[13] for r in route):missing.append('沒有可配對的有效 GPS，請比對 SR 手機端定位')
 if not any(r[9] not in ('','unknown') for r in motion):missing.append('缺明確轉向來源，請參照 lane 與控制狀態')
 if not d['lead']:missing.append('缺前車訊息')
 if not frames:missing.append('缺模型輸出')
 return section('資料完整性 · 先看這裡','<br>'.join(missing) or '已找到主要訊號，仍需核對各時段的資料完整性。')+h
