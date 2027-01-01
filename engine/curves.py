"""Offline diagnostics only. Never sends control data."""
import math, statistics as stats, json
from collections import Counter
from curve15 import CurveCentering,MIN_SPEED
from curve2 import geometry

def value(d,key):
 v=d.get(key)
 return round(float(v),7) if isinstance(v,(int,float)) and math.isfinite(v) else ''
def event(raw):
 if 'curveCenteringV2Observe' not in raw:return
 try:
  o=json.loads(raw)
  if not isinstance(o,dict):return
  m=o.get('msg',o)
  if isinstance(m,str) and m.startswith('{'):m=json.loads(m)
  if isinstance(m,str) and m=='curveCenteringV2Observe':m=o
  if not isinstance(m,dict) or m.get('event',m.get('name',m.get('msg')))!='curveCenteringV2Observe':return
  if m.get('version')!=2 or m.get('mode')!='observe_only':return
  return m
 except (ValueError,TypeError):return
class Review:
 def __init__(self):
  self.v1=CurveCentering();self.v15=CurveCentering();self.last=0;self.frame=-1
  self.timing=[];self.speed=None;self.rows=[];self.live=[];self.v15flag='未記錄';self.cs=None;self.lat=None;self.gate=None;self.near=0;self.cal=None
 def feed(self,e,t,w):
  if w=='initData':
   for kv in e.initData.params.entries:
    if kv.key=='ModelCurveCenteringV15ClosedCourse':self.v15flag={b'1':'開啟',b'0':'關閉'}.get(bytes(kv.value),'未知')
  elif w=='logMessage':
   m=event(e.logMessage)
   if m:
    self.live.append([t,value(m,'frame_id'),str(m.get('reason',''))[:40],m.get('v15_test_requested',''),value(m,'recorded_v1_delta'),value(m,'model_inward_bias_m'),value(m,'ego_midpoint_offset_m'),value(m,'lane_curvature')])
  elif w=='carState':
   c=e.carState
   self.speed=(t,c.vEgo) if c.canValid and not c.canTimeout else None
   self.gate=str(c.gearShifter)=='drive' and not (c.steeringPressed or c.leftBlinker or c.rightBlinker or c.steerFaultTemporary or c.steerFaultPermanent)
  elif w=='carControl':self.lat=(t,e.carControl.latActive)
  elif w=='controlsState':
   cs=e.controlsState
   self.cs=(t,cs.activeLaneLine,cs.modelCurveCenteringEnabled,cs.modelCurveCenteringDelta,str(cs.steeringTargetSource))
  elif w=='carrotMan':
   c=e.carrotMan;self.near=t if c.activeCarrot>1 and 0<c.xDistToTurn<100 else 0
  elif w=='liveCalibration':self.cal=str(e.liveCalibration.calStatus)=='calibrated'
  elif w=='modelV2':
   m=e.modelV2
   self.timing.append((t,m.frameId,round(1000*m.modelExecutionTime,3),round(m.frameDropPerc,6)))
   if not m.timestampEof or m.timestampEof<=self.last or m.frameId<=self.frame or m.timestampEof-self.last>200000000:
    self.v1.reset();self.v15.reset()
   fresh=m.timestampEof>self.last and m.frameId!=self.frame
   self.last=m.timestampEof;self.frame=m.frameId
   speed=self.speed[1] if self.speed and abs(t-self.speed[0])<=.1 else None
   cs=self.cs if self.cs and abs(t-self.cs[0])<=.1 else None
   moving=speed is not None and math.isfinite(speed) and speed>=MIN_SPEED
   if not moving or not fresh:
    self.v1.reset();self.v15.reset();return
   geo=geometry(m)
   # Ungated geometry replay is intentionally comparable even in lane mode.
   a=self.v1.update(m,speed);b=self.v15.update(m,speed,gentle_bend_test=True)
   reason='candidate'
   if cs is None or not self.lat or abs(t-self.lat[0])>.1:reason='no_control'
   elif cs[1]:reason='lane_mode'
   elif not self.lat[1]:reason='lat_inactive'
   elif not self.gate:reason='driver_or_vehicle'
   elif str(m.meta.laneChangeState)!='off' or str(m.meta.desire)!='none':reason='maneuver'
   elif self.near and abs(t-self.near)<.25:reason='near_turn'
   elif self.cal!=True:reason='calibration_unknown'
   elif not 0<=t-m.timestampEof/1e9<=.2:reason='stale_model'
   elif not cs[2]:reason='centering_off_or_unknown'
   dr=geo.get('direction',0);ego=geo.get('ego_midpoint_offset_m')
   self.rows.append([t,m.frameId,round(speed*3.6,2),reason,cs[2] if cs else '',round(cs[3],9) if cs else '',cs[4] if cs else '',round(m.action.desiredCurvature,8),round(a,9),round(b,9),round(b*speed*speed,5),geo['reason'],dr,geo.get('large_radius_candidate',''),value(geo,'lane_curvature'),value(geo,'model_inward_bias_m'),value(geo,'ego_midpoint_offset_m'),round(dr*ego,5) if dr and ego is not None else ''])
 def write(self,out,base,events,tab):
  rows=self.rows
  tab(out/'centering.csv','s frame kph gate recordedEnabled recordedDelta_per_m targetSource raw_per_m V1_sim_per_m V15_sim_per_m V15_sim_accel V2_reason direction largeRadius laneCurve_per_m modelInward_m egoOffsetRight_m egoInward_m',([round(r[0]-base,3)]+r[1:] for r in rows))
  tab(out/'V2-observed.csv','s frame reason v15Requested recordedDelta modelInward_m egoOffsetRight_m laneCurvature',([round(r[0]-base,3)]+r[1:] for r in self.live))
  tab(out/'model-timing.csv','s frame execution_ms drop_ratio_raw',([round(t-base,3),j,x,y] for t,j,x,y in self.timing))
  ms=sorted(x[2] for x in self.timing if 0<x[2]<10000)
  timing=('模型執行時間中位數 %.1f ms，P95 %.1f ms，超過 50 ms 有 %d / %d 幀。'%(stats.median(ms),ms[math.ceil(.95*len(ms))-1],sum(m>50 for m in ms),len(ms))) if ms else '未記錄有效模型耗時。'
  spans=[];seq=[];phases=[]
  def close():
   if len(seq)<4 or seq[-1][0]-seq[0][0]<.13:return
   t=seq[0][0];u=seq[-1][0];right=seq[0][12]>0
   label=('右彎' if right else '左彎')
   v=[r[15] for r in seq];g=[r[17] for r in seq];peak=max(range(len(g)),key=lambda j:abs(g[j]))
   delta=max(seq,key=lambda r:abs(r[9]))[9]
   spans.append([round(t-base,2),round(u-base,2),label,len(seq),round(stats.mean(r[2] for r in seq),1),sum(r[13] for r in seq),round(stats.median(v)*100,1),round(stats.median(g)*100,1),round(g[peak]*100,1),sum(r[8]!=0 for r in seq),sum(r[9]!=0 for r in seq),sum(r[5] not in ('',0) for r in seq)])
   for j,part in enumerate(('前段','中段','後段')):
    samples=seq[j*len(seq)//3:(j+1)*len(seq)//3]
    phases.append([len(spans),label,part,round(samples[0][0]-base,3),round(samples[-1][0]-base,3),round(stats.median(r[15] for r in samples)*100,2),round(stats.median(r[17] for r in samples)*100,2),round(stats.mean(r[2] for r in samples),2),round(max(abs(r[10]) for r in samples),5)])
   if abs(g[peak])>=.15:events.append((seq[peak][0],label+' 車身估計偏'+('內' if g[peak]>0 else '外')+' ≥15cm'))
   if delta:events.append((max(seq,key=lambda r:abs(r[9]))[0],label+' V1.5 離線修正候選'))
   elif stats.median(v)>.12:events.append((seq[len(seq)//2][0],label+' V2 幾何內偏候選'))
  for r in rows:
   if seq and (r[12]!=seq[-1][12] or r[0]-seq[-1][0]>.15):close();seq=[]
   if r[12] and r[15]!='' and r[17]!='':seq.append(r)
  close()
  tab(out/'bends.csv','start_s end_s turn frames kph largeRadiusFrames medianModelIn_cm medianEgoIn_cm extremeEgoIn_cm V1simFrames V15simFrames recordedFrames',spans)
  tab(out/'bend-phases.csv','bend direction third start_s end_s medianModelIn_cm medianEgoIn_cm kph peakV15simAccel',phases)
  levels=Counter(r[11] for r in rows)
  def summary(r):return '<tr>'+''.join('<td>'+str(x)+'</td>' for x in r)+'</tr>'
  chart=''.join(summary([r[0],r[1],r[2],r[6],r[7],r[8],r[10],r[11]]) for r in spans[:50])
  if not chart:chart='<tr><td colspan="8">沒有連續符合幾何門檻的彎道；不代表路線全直。</td></tr>'
  known=[r for r in rows if r[5]!='']
  return f'''<section><h2>模型執行時間</h2>{timing}取自 modelV2，不代表 JetLink 純推論延遲，無法據此判定當時是否在 Mac 分析。</section><section><h2>彎道置中 ｜ V1.5 與 V2</h2>
<p>模型有效樣本 {len(rows)} 幀，車道線模式 {sum(r[3]=='lane_mode' for r in rows)} 幀。V1.5 啟動參數快照為「{self.v15flag}」。鄰近控制紀錄 {len(known)} 幀，其中共用置中修正非零 {sum(r[5]!=0 for r in known)} 幀。這個訊號無法單獨分辨 V1 和 V1.5。</p>
<p><b>相同模型輸出重算</b>　V1 非零 {sum(r[8]!=0 for r in rows)} 幀，V1.5 非零 {sum(r[9]!=0 for r in rows)} 幀，差異 {sum(r[8]!=r[9] for r in rows)} 幀。按原版四幀確認與限幅重算。此處刻意比較幾何條件，沒有重現完整車控或閉環路徑；centering.csv 的 gate 另列模式及可觀測限制。</p>
<p><b>V2 純觀察</b>　實錄事件 {len(self.live)} 筆，離線幾何判為彎道 {levels['curve']} 幀，其中大半徑 {sum(r[13]==True for r in rows)} 幀，車道信心不足 {levels['lane_confidence']} 幀。V2 不輸出方向盤命令。僅收有效車況、約 30 km/h 以上的模型樣本。沒有事件可能是未記錄。</p>
<p>車道中心依左右車道線估算。正值偏彎內，負值偏彎外。模型偏移取前方 10、20、30 公尺的中位數，車身偏移取當前位置；並非實測輪胎距離。每段至少四幀。下表最多 50 段，全部在 bends.csv。bend-phases.csv 把可見區間按幀數分為前中後三段，片段邊界可能截斷彎道，不能直接當成入彎、彎頂與出彎。</p>
<div style="overflow:auto"><table><tr><th>起秒</th><th>迄秒</th><th>方向</th><th>模型中位 cm</th><th>車身中位 cm</th><th>最大偏移 cm</th><th>V1.5 模擬幀</th><th>實錄修正幀</th></tr>{chart}</table></div></section>'''
