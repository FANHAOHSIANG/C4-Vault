"""Offline CAN frame inventory and short interruptions in published radar tracks."""
from collections import defaultdict, Counter
import math

GROUPS = [('camera',range(0x180,0x185),32), ('front',range(0x210,0x220),32),
          ('corner-A',range(0x241,0x250),24), ('corner-B',range(0x279,0x288),24),
          ('lane',[0x1B5],None), ('shape',[0x2BA,0x2BC],None)]
WATCH = {address:(name,size) for name,ids,size in GROUPS for address in ids}

class Inventory:
 def __init__(self):
  self.bins={}
 def feed(self,t,c):
  if c.src>=128 or c.address not in WATCH:return
  key=(c.src,c.address,len(c.dat))
  item=self.bins.setdefault(key,[0,t,t,0,b'',0])
  if item[0] and t>=item[2]:
   item[3]=max(item[3],t-item[2])
   item[5]+=int(c.dat!=item[4])
  item[0]+=1
  item[2]=max(t,item[2])
  item[4]=c.dat
 def rows(self):
  for (bus,address,size),(n,start,end,gap,_,changes) in sorted(self.bins.items()):
   name,want=WATCH[address]
   yield [bus,hex(address),name,size,n,round((n-1)/(end-start),2) if end>start else '',
          round(gap*1000),changes,'unknown' if want is None else 'match' if want==size else 'mismatch']

def tracks(r):
 out=[]
 for side,l in zip('LCR',(r.leadLeft,r.leadOne,r.leadRight)):
  if l.status and l.radar and l.radarTrackId>0 and 0<l.dRel<=180 and math.isfinite(l.vRel):
   out.append((l.radarTrackId,side,float(l.dRel),float(l.vRel)))
 return tuple(out)

def interruptions(rows):
 # Missing packets are a transport gap, not evidence a particular target disappeared.
 live={}
 prev=None
 for t,found in rows:
  if prev is not None and not 0<t-prev<=.18:live.clear()
  prev=t
  ids=Counter(x[0] for x in found)
  for key in list(live):
   if t-live[key][0]>.85 or ids[key]>1:del live[key]
  for key,side,d,v in found:
   if ids[key]!=1:continue
   old=live.get(key)
   streak=1
   if old:
    last,oldside,dist,vel,n,missing=old
    dt=t-last
    if abs(d-(dist+vel*dt))<=2+.5*dt and abs(v-vel)<=4:
     if missing is not None and n>=3 and t-missing>=.099:
      yield (missing,t,oldside,side,dist,d)
     if missing is None:streak=n+1
   live[key]=(t,side,d,v,streak,None)
  for key,item in list(live.items()):
   if key not in ids and item[-1] is None:live[key]=(*item[:-1],t)

def report(inventory,data,base,out,events,tab):
 rows=list(inventory.rows())
 tab(out/'sensor-inventory.csv','bus id candidate bytes count hz max_gap_ms changes length_check',rows)
 gaps=list(interruptions(data['published_tracks']))
 tab(out/'track-gaps.csv','start_s return_s gap_ms before after range_before_m range_after_m',
     [[round(a-base,3),round(b-base,3),round(1000*(b-a)),left,right,round(d,2),round(e,2)]
      for a,b,left,right,d,e in gaps])
 for start,*_ in gaps: events.append((start,'雷達目標追蹤中斷候選'))
 last=False
 for row in data['lead']:
  risk=bool(row[-1])
  if risk and not last:events.append((row[0],'前方切入風險訊號'))
  last=risk
 matched=Counter(x[2] for x in rows if x[-1]=='match' and x[4]>1 and x[7]>0)
 seen='、'.join('%s %d 組'%(name,n) for name,n in sorted(matched.items())) or '沒有符合長度且內容變化的候選訊號'
 return (f'<section><h2>感測器與追蹤連續性</h2><p>{seen}。依匯流排、訊息編號與長度分組。'
         '符合 EV6 封包長度不代表已確認本車的感測器或位置。詳見 sensor-inventory.csv。</p>'
         f'<p>雷達目標短暫中斷候選 {len(gaps)} 次。含雷達編號的樣本 {sum(bool(v) for _,v in data["published_tracks"])} 筆。'
         '只比較已發布的左、中、右目標。切換前車、遮蔽或重新分配編號都可能影響統計。詳見 track-gaps.csv。</p></section>')
