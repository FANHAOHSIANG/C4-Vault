from pathlib import Path
import argparse, sys, math, time, os, re, bz2, csv, json, subprocess, zipfile, tempfile, hashlib, shutil, html, bisect
from collections import Counter, defaultdict
import capnp,zstandard as zs,numpy as np
HERE=Path(__file__).resolve().parent
sys.path.insert(0,str(HERE))
from curves import Review
import diagnostics, vsm, track_review
LOG=capnp.load(str(HERE/'log.capnp'))
IDS={0x165,0x16a,0x1ba,0x1e5,0x2fa,0x413,0x4eb}
CAMS={'roadEncodeIdx':'f','wideRoadEncodeIdx':'e','driverEncodeIdx':'d'}
LIMIT=450000000
def video_modules():
 global cv, ort, imageio_ffmpeg
 import cv2 as cv, onnxruntime as ort, imageio_ffmpeg
 cv.setNumThreads(2)
def log(s):print(s,flush=True)
def tab(path,fields,rows):
 with path.open('w',encoding='utf-8-sig',newline='') as f:
  w=csv.writer(f);w.writerow(fields.split())
  for row in rows:w.writerow(["'"+v if isinstance(v,str) and v.startswith(('=','+','-','@')) else v for v in row])
def parse(path,inventory=None):
 review=Review();data=defaultdict(list);idx=defaultdict(dict);counts=Counter()
 with path.open('rb') as f:
  reader=zs.ZstdDecompressor().stream_reader(f) if path.suffix=='.zst' else bz2.BZ2File(f) if path.suffix=='.bz2' else f
  raw=reader.read(512*1024*1024)
 if len(raw)>=512*1024*1024:raise ValueError('單段解壓資料過大')
 for e in LOG.Event.read_multiple_bytes(raw):
  w=e.which()
  if w=='sentinel' and e.valid:data['boundary'].append((e.logMonoTime,str(e.sentinel.type)))
  if not e.valid:continue
  t=e.logMonoTime/1e9
  review.feed(e,t,w)
  diagnostics.capture(data,e,t,w)
  if w=='clocks' and e.clocks.wallTimeNanos>1_500_000_000_000_000_000 and not data['clock']:
   data['clock'].append((e.logMonoTime/1e9, e.clocks.wallTimeNanos/1e9))
  if w in CAMS:
   q=getattr(e,w)
   if q.timestampSof:idx[CAMS[w]][int(q.segmentId)]=q.timestampSof/1e9
  elif w=='can':
   for c in e.can:
    if inventory is not None:inventory.feed(t,c)
    if c.address in IDS:
     tag=f'{c.src}/0x{c.address:X}';counts[tag]+=1
     data['can'].append((t,tag,c.dat.hex()))
  elif w=='carState':
   c=e.carState
   if not c.canValid or c.canTimeout:continue
   data['car'].append((t,c.vEgo*3.6,c.steeringAngleDeg,c.aEgo,c.yawRate,c.steeringPressed,c.leftBlinker or c.rightBlinker,c.leftBlindspotOem if c.blindspotSplitSourcesValid else c.leftBlindspot,c.rightBlindspotOem if c.blindspotSplitSourcesValid else c.rightBlindspot,c.leftRearLongDist,c.rightRearLongDist,c.blindspotSplitSourcesValid))
  elif w=='radarState':
   r=e.radarState
   data['published_tracks'].append((t,track_review.tracks(r)))
   data['radar'].append((t,*[round(l.dRel,2) if l.status and l.radar else '' for l in (r.leadLeft,r.leadOne,r.leadRight)]))
  elif w=='carControl':data['ctrl'].append((t,e.carControl.latActive,e.carControl.longActive))
  elif w=='modelV2':
   m=e.modelV2;v=m.nooReadout
   data['noo'].append((t,v.present,v.baseActive or v.parallaxActive,v.baseBefore,v.baseAfter,v.parallaxBefore,v.parallaxAfter))
  elif w=='carrotMan':
   c=e.carrotMan;p=c.preHud
   data['nav'].append((t,c.desiredSource[:48],c.desiredSpeed,c.atcType[:40],c.atcAdaptiveTargetKph,p.source[:12],p.distanceM,p.targetKph,p.progressPct,c.xDistToTurn,c.vTurnSpeed))
  elif w=='selfdriveState':
   x=e.selfdriveState
   if x.atcTurnStartMonoTime and 0<=t-x.atcTurnStartMonoTime/1e9<1:data['cue'].append((t,str(x.atcTurnDirection)))
 if not data['car']:raise ValueError('沒有有效 carState，請核對分支及 rlog')
 for rows in data.values():rows.sort()
 return data,idx,counts,review
def nearest(rows,t,age=.25):
 i=bisect.bisect_left(rows,(t,))
 r=min(rows[max(0,i-1):i+1],key=lambda x:abs(t-x[0]),default=None)
 return r if r and abs(t-r[0])<=age else None
class Detector:
 def __init__(self,device):
  video_modules()
  opt=ort.SessionOptions();opt.intra_op_num_threads=2;opt.enable_mem_pattern=False;opt.execution_mode=ort.ExecutionMode.ORT_SEQUENTIAL
  providers=ort.get_available_providers()
  gpu=('DmlExecutionProvider',{'device_id':str(device)}) if sys.platform=='win32' else 'CoreMLExecutionProvider'
  self.session=None
  if device>=0 and (gpu[0] if isinstance(gpu,tuple) else gpu) in providers:
   try:self.session=ort.InferenceSession(str(HERE/'car.onnx'),sess_options=opt,providers=[gpu,'CPUExecutionProvider'])
   except Exception:pass
  if self.session is None:self.cpu(opt)
  self.opt=opt
  self.grid=np.concatenate([np.stack(np.meshgrid(np.arange(n),np.arange(n)),axis=-1).reshape(-1,2) for n in (80,40,20)])
  self.stride=np.repeat([8,16,32],[6400,1600,400])[:,None]
 def cpu(self,opt):self.session=ort.InferenceSession(str(HERE/'car.onnx'),sess_options=opt,providers=['CPUExecutionProvider'])
 def find(self,im,window=False):
  h,w=im.shape[:2];s=640/max(h,w);a,b=int(w*s),int(h*s)
  x=np.full((640,640,3),114,np.float32);x[:b,:a]=cv.resize(im,(a,b))[:,:,::-1]
  inp={self.session.get_inputs()[0].name:np.ascontiguousarray(x.transpose(2,0,1)[None])}
  try:y=self.session.run(None,inp)[0][0]
  except Exception:self.cpu(self.opt);y=self.session.run(None,inp)[0][0]
  cls=y[:,5:].argmax(1);sc=y[:,4]*y[:,5:].max(1)
  m=np.where((sc>.38)&np.isin(cls,[1,2,3,5,7]))[0]
  if not len(m):return []
  xy=(y[m,:2]+self.grid[m])*self.stride[m]/s;wh=np.exp(y[m,2:4])*self.stride[m]/s
  boxes=np.c_[xy-wh/2,wh].astype(int)
  out=[]
  for j in np.asarray(cv.dnn.NMSBoxes(boxes.tolist(),sc[m].tolist(),.38,.5)).flatten():
   x,y,bw,bh=boxes[j];cx=(x+bw/2)/w;cy=(y+bh/2)/h
   if window or (.03<cx<.97 and .27<cy<.96 and bw>.044*w and bh>.065*h and (cx<.35 or cx>.65)):
    out.append(('L' if cx<.35 else 'R',int(cls[m[j]]),round(float(sc[m[j]]),3),int(x),int(y),int(bw),int(bh)))
  return out
def overlay(frame,s,x,y,size=.54):
 cv.putText(frame,s,(x,y),cv.FONT_HERSHEY_SIMPLEX,size,(0,0,0),3,cv.LINE_AA);cv.putText(frame,s,(x,y),cv.FONT_HERSHEY_SIMPLEX,size,(255,255,255),1,cv.LINE_AA)
def encode(dest):
 return subprocess.Popen([imageio_ffmpeg.get_ffmpeg_exe(),'-v','error','-y','-f','rawvideo','-pix_fmt','bgr24','-s','1280x720','-r','10','-i','-','-an','-threads','2','-c:v','libx264','-preset','veryfast','-crf','23','-pix_fmt','yuv420p','-movflags','+faststart',str(dest)],stdin=subprocess.PIPE)
def video(files,idx,data,base,work,det,events,notes,side_review=None):
 src={};hits=[];seen=Counter();sync={}
 for k,path in files.items():
  cap=cv.VideoCapture(str(path))
  if not cap.isOpened():notes.append(k+' 無法解碼');continue
  if k=='d' and side_review and (int(cap.get(cv.CAP_PROP_FRAME_WIDTH)),int(cap.get(cv.CAP_PROP_FRAME_HEIGHT)))!=side_review.shape:
   notes.append('DM 解析度不符，未輸出車內影像，請重新圈窗。');cap.release();continue
  pairs=sorted((t,n) for n,t in idx.get(k,{}).items() if abs(t-base)<100)
  if k=='d' and side_review:
   dm_aligned=len(pairs)>=2 and all(i2>i1 and t2>t1 for (t1,i1),(t2,i2) in zip(pairs,pairs[1:]))
   if not dm_aligned:pairs=[]
  if len(pairs)<2:notes.append(k+' 缺影格索引，採 20 fps 近似對齊');pairs=[(base+j/20,j) for j in range(1200)]
  src[k]=[cap,pairs,-1,None];sync[k]=0
 if not src:return [],{},0
 end=min(90,max(v[1][-1][0] for v in src.values())-base+.05)
 out=encode(work/'Replay.mp4');frames=0;ended=set()
 try:
  for step in range(max(1,round(end*10))):
   t=base+step/10;c=nearest(data['car'],t)
   canvas=np.full((720,1280,3),(26,21,17),np.uint8)
   for k,(x0,y0,label) in {'f':(0,0,'FRONT'),'e':(640,0,'WIDE'),'d':(0,360,'DRIVER')}.items():
    if k not in src or k in ended:overlay(canvas,label+' / OFF',x0+18,y0+34);continue
    cap,pairs,last,prev=src[k];r=nearest(pairs,t,.075)
    if not r:continue
    target=r[1]
    if target<last:continue
    if last==target:im=prev
    else:
     ok=True
     while last<target:
      ok=cap.grab();last+=1
      if not ok:break
     if not ok:ended.add(k);continue
     ok,im=cap.retrieve()
     if not ok:ended.add(k);continue
     src[k][2:]=[last,im]
    if im is None:continue
    sync[k]+=1
    if k=='d' and side_review:
     window=side_review.step(im,target,r[0],base,data['car'],dm_aligned)
     if window is not None:canvas[y0:y0+360,x0:x0+640]=window
     continue
    tile=cv.resize(im,(640,360))
    if k in ('e','f') and step%(3 if k=='e' else 5)==0:
     boxes=det.find(tile)
     for side,cls,conf,x,y,w,h in boxes:
      cv.rectangle(tile,(x,y),(x+w,y+h),(28,211,255),2)
      overlay(tile,side+' '+str(conf),max(4,x),max(24,y),.45)
     for side in sorted(set(z[0] for z in boxes)):
      if not c:continue
      j=0 if side=='L' else 1;rd=nearest(data['radar'],t)
      bsd=any(row[7+j] for row in data['car'][bisect.bisect_left(data['car'],(t-.4,)):bisect.bisect_left(data['car'],(t+.4,))])
      dist=c[9+j];good=0.01<abs(dist)<150
      hits.append((round(t-base,2),k,side,round(c[1],1),int(bsd),'OEM' if c[11] else 'combined',round(dist,2) if good else '',rd[1+2*j] if rd else '',max(z[2] for z in boxes if z[0]==side)))
      if 0<t-seen[(k,side)]<.65:events.append((t,'旁車候選 '+side+' '+k+' / '+('BSD 同時亮' if bsd else 'BSD 未亮')))
      seen[(k,side)]=t
    overlay(tile,label+'  #'+str(target),14,26);canvas[y0:y0+360,x0:x0+640]=tile
   if len(ended)==len(src):break
   overlay(canvas,'C4 VAULT    +%.1fs'% (t-base),672,414,.83)
   if c:
    overlay(canvas,'%.1f km/h     steer %+.1f deg    %+.2f m/s2'%(c[1],c[2],c[3]),672,474,.62)
    overlay(canvas,'Blind spot    L %d    R %d   /   %s'%(c[7],c[8],'OEM' if c[11] else 'combined'),672,520,.62)
   nav=nearest(data['nav'],t);noo=nearest(data['noo'],t)
   if nav:overlay(canvas,'PRE %s  %dm  %d km/h     ATC %s'%(nav[5] or '-',nav[6],nav[7],nav[3]),672,570)
   if noo:overlay(canvas,'NOO readout   '+('active' if noo[1] and noo[2] else 'present' if noo[1] else 'no evidence'),672,620)
   overlay(canvas,'10 fps   /   local replay   /   no audio',672,675)
   out.stdin.write(canvas.tobytes());frames+=1
   if step%100==0:log('同步回放 %.1f / %.1f 秒'%(step/10,end))
 finally:
  out.stdin.close();rc=out.wait()
  for v in src.values():v[0].release()
 if rc or not any(sync.values()):raise ValueError('影片編碼失敗或無可用影格')
 return hits,sync,frames/10
def analyze(data,base,out,events):
 rows=[];c=data['car'];last={};marks=Counter()
 for t in np.arange(c[0][0],c[-1][0],.1):
  car=nearest(c,t,.07)
  if not car:continue
  ctrl=nearest(data['ctrl'],t);nav=nearest(data['nav'],t);noo=nearest(data['noo'],t);rad=nearest(data['radar'],t);cue=nearest(data['cue'],t)
  pre=bool(nav and nav[5] and nav[7]>0)
  atc=bool(nav and nav[3].strip().lower() not in ('','none','0','off','-'))
  flags={'PRE 限速發布':pre,'ATC 指引':atc,'ATC 音效提示':bool(cue),'NOO 讀出套用':bool(noo and noo[1] and noo[2]),'左盲點':car[7],'右盲點':car[8],'減速度超過 2.5 m/s²':car[3]<-2.5}
  for label,on in flags.items():
   if on:
    marks[label]+=1
    if not last.get(label):events.append((t,label))
   last[label]=on
  rows.append([round(t-base,2),*[round(v,4) for v in car[1:]],*(ctrl[1:] if ctrl else ['']*2),*(rad[1:] if rad else ['']*3),*(nav[1:] if nav else ['']*10),*(noo[1:] if noo else ['']*6),cue[1] if cue else ''])
 tab(out/'trace.csv','s kph steer_deg accel yaw_rad_s hands blink bsdL bsdR rearL rearR oem_split latAct longAct radarL radarFront radarR speedSource desiredKph atcType atcKph preSource preDist preKph preProgress turnDist vTurn nooPresent nooApplied baseBefore baseAfter paraBefore paraAfter atcCue',rows)
 if len(rows)<2:raise ValueError('車況樣本太少')
 a=np.array([r[:7] for r in rows],float);osc=0;turns=0
 for i in range(0,len(a)-39,10):
  win=a[i:i+40]
  if np.max(np.diff(win[:,0]))>.2 or min(win[:,1])<6 or np.any(win[:,6]):continue
  st=np.convolve(win[:,2],np.ones(4)/4,'valid');d=np.diff(st)
  if max(abs(win[:,4]))<.055 and abs(np.mean(st))<8 and np.ptp(st)>2.4 and not np.any(win[:,5]):
   v=st-np.median(st);z=np.sign(v[abs(v)>.8])
   if np.count_nonzero(np.diff(z))>=4 and (not osc or win[20,0]>osc+4):
    osc=win[20,0];events.append((base+osc,'近直線方向盤反覆修正候選'))
  lat=win[:,1]/3.6*abs(win[:,4]);jerk=abs(np.diff(np.convolve(win[:,3],np.ones(5)/5,'valid')))*10
  if max(lat)>1.2 and (max(jerk)>2.5 or max(lat)>2.8) and (not turns or win[20,0]>turns+4):
   turns=win[20,0];events.append((base+turns,'彎道加速度異常候選'))
 return marks,round(np.mean(a[:,1]),1)
def unique(events):
 prev={};result=[]
 for t,label in sorted(events):
  if t-prev.get(label,-100)>3:result.append((t,label))
  prev[label]=t
 return result
def package(out,files,dst,limit=LIMIT):
 z=out/'temp.zip'
 with zipfile.ZipFile(z,'w',zipfile.ZIP_DEFLATED,compresslevel=3) as w:
  for path in files:
   if path.stat().st_size>limit:raise ValueError('超出 ZIP 上限')
   w.write(path,path.name,compress_type=zipfile.ZIP_STORED if path.suffix=='.mp4' else zipfile.ZIP_DEFLATED)
 if z.stat().st_size>limit:raise ValueError('超出 ZIP 上限')
 with zipfile.ZipFile(z) as w:
  if w.testzip():raise IOError('ZIP 校驗錯誤')
 z.replace(dst)
def process(folder,args):
 report=folder.parent/'C4-Analysis'/folder.name
 if report.parent.is_symlink() or report.is_symlink():raise ValueError('拒絕連結目錄')
 report.mkdir(parents=True,exist_ok=True)
 if shutil.disk_usage(report).free<1_000_000_000:raise ValueError('請保留 1 GB 分析空間')
 path=next((folder/n for n in ['rlog.zst','rlog.bz2','rlog'] if (folder/n).is_file()),None)
 if not path or path.is_symlink():raise ValueError('缺少 rlog')
 files={}
 if args.vsm and args.dm: raise ValueError('側窗模式不可包含完整車內原圖')
 for k in ('fed' if args.dm or args.vsm else 'fe'):
  for ext in ('hevc','mp4','ts'):
   p=folder/(k+'camera.'+ext)
   if p.is_file() and not p.is_symlink() and p.stat().st_size:files[k]=p;break
 log('讀取車況與 CAN')
 inventory=track_review.Inventory()
 data,idx,counts,review=parse(path,inventory);base=min([x.get(0,data['car'][0][0]) for x in idx.values()]+[data['car'][0][0]])
 events=[];notes=[];hits=[];sync={};length=0;provider='沒有影片'
 with tempfile.TemporaryDirectory(dir=report) as tmp:
  out=Path(tmp)
  curve_html=review.write(out,base,events,tab)
  marks,speed=analyze(data,base,out,events)
  curve_html+=diagnostics.write(data,base,out,events,tab,nearest)
  curve_html+=track_review.report(inventory,data,base,out,events,tab)
  side_review=None;special=[];vsm_events=[];panel=''
  if files:
   det=Detector(args.device)
   if args.vsm and 'd' in files:
    side_review=vsm.Review(vsm.read_config(folder,args.vsm),args.device,det,nearest)
   hits,sync,length=video(files,idx,data,base,out,det,events,notes,side_review)
   if side_review:
    vsm_events,special,panel=side_review.finish(out,tab,length,data['car'],base)
    for start,end,side,kind,track in vsm_events:
     events.append((base+start,'VSM '+side+' '+vsm.LABELS[kind]))
   provider=', '.join(det.session.get_providers())
  else:notes.append('缺少影像，僅完成日誌分析。影格時間索引不等於有原始影片。')
  if 'e' not in files:notes.append('廣角原片缺少，側方視野受限。')
  if args.dm and 'd' not in files:notes.append('缺少 DM 原片。')
  if args.vsm:
   notes.append('VSM 僅輸出圈選側窗，分享前請確認遮罩。' if sync.get('d') else '缺少可用 DM 影像，未分析 VSM。')
  elif not args.dm:notes.append('未選用車內 DM 影像。')
  if length and length+1<data['car'][-1][0]-base:notes.append('影片短於車況日誌，後段事件可能無對應影像。')
  ev=unique(events)
  tab(out/'side.csv','s camera side kph BSD source rear_raw front_side_radar_m confidence',hits)
  tab(out/'can.csv','s bus_id payload_hex',[(round(t-base,4),tag,raw) for t,tag,raw in data['can']])
  times=[r[0] for r in data['can']];by=[]
  for t,label in ev:
   f=nearest(data['car'],t);g=nearest(data['car'],t+3)
   ix=bisect.bisect_left(times,t-.5);iy=bisect.bisect_right(times,t+.5)
   by.append([round(t-base,2),label,round(f[1],1) if f else '',round(g[1]-f[1],1) if f and g else '',json.dumps(Counter(x[1] for x in data['can'][ix:iy]))])
  tab(out/'events.csv','s event speedKph deltaKph3s can_count_1s',by)
  windows=[]
  for t,label in ev:
   rows=data['car'][bisect.bisect_left(data['car'],(t-2,)):bisect.bisect_right(data['car'],(t+4,))]
   if not rows:continue
   nav=nearest(data['nav'],t);ctrl=nearest(data['ctrl'],t)
   windows.append([round(t-base,2),label,round(min(r[1] for r in rows),1),round(max(r[1] for r in rows),1),round(min(r[3] for r in rows),2),round(max(abs(r[4]*r[1]/3.6) for r in rows),2),round(max(r[2] for r in rows)-min(r[2] for r in rows),2),*(ctrl[1:] if ctrl else ['','']),*(nav[1:8] if nav else ['']*7)])
  tab(out/'windows.csv','s event min_kph max_kph min_accel max_abs_lateral_accel steer_span latActive longActive desiredSource desiredSpeed atcType atcTarget preSource preDist preTarget',windows)
  cross=[]
  for tag in counts:
   q=[(round(t-base,3),raw) for t,k,raw in data['can'] if k==tag]
   bins=defaultdict(set)
   for t,raw in q:bins[int(t*2)].add(raw)
   for cam in 'ef':
    for side in 'LR':
     bins_hit={int(h[0]*2) for h in hits if h[1]==cam and h[2]==side}
     if not bins_hit:continue
     for j in range(min(len(q[0][1])//2,32)):
      def values(i):return {b[j*2:j*2+2] for b in bins[i] if len(b)>2*j}
      yes=[len(values(k)) for k in bins if k in bins_hit];no=[len(values(k)) for k in bins if k not in bins_hit]
      cross.append([tag,cam,side,j,len(yes),sum(v>1 for v in yes),len(no),sum(v>1 for v in no)])
  tab(out/'cross.csv','bus_id camera side byte_0based detection_bins varied_with other_bins varied_other',cross)
  clips=[];chosen=[]
  for t,label in sorted(ev,key=lambda e:(-1 if any(k in e[1] for k in ("AEB","FCW","故障","前車等速","退出")) else 0 if ('方向盤' in e[1] or '彎道' in e[1] or 'V1.5' in e[1] or 'V2' in e[1] or '車身估計' in e[1]) else 1 if ('追蹤中斷' in e[1] or '切入風險' in e[1] or 'PRE' in e[1] or 'NOO' in e[1] or 'ATC' in e[1]) else 2,e[0])):
   at=t-base
   if label.startswith('VSM ') or not 0<=at<length or any(abs(v-at)<5 for v in chosen):continue
   chosen.append(at)
   if len(chosen)>=6:break
  if length and not chosen and not special:chosen=[length/2];notes.append('沒有可擷取事件，改附代表片段。')
  intervals=special+[(max(0,at-3),max(0,at-3)+7,f'clip-{j+1:02d}-{at:.1f}s.mp4') for j,at in enumerate(sorted(chosen))]
  for begin,stop,name in intervals:
   p=out/name
   subprocess.run([imageio_ffmpeg.get_ffmpeg_exe(),'-v','error','-y','-ss',str(begin),'-i',str(out/'Replay.mp4'),'-t',str(stop-begin),'-an','-c:v','libx264','-threads','2','-preset','veryfast','-b:v','2M','-maxrate','3M','-bufsize','4M',str(p)],check=True)
   clips.append(p)
  def esc(s):return html.escape(str(s))
  def stat(s):return '%.1f 秒'%(marks[s]/10)
  def fmt(s):return ' / '.join(f'{k} {v}' for k,v in s.items()) or '未觀測'
  timeline=''.join(f'<tr><td>{t}</td><td>{esc(l)}</td><td>{s}</td><td>{d}</td></tr>' for t,l,s,d,_ in by)
  body=f"""<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width,initial-scale=1"><title>C4 行程分析</title><style>body{{max-width:960px;margin:36px auto;padding:0 22px;background:#f3f6f7;color:#163547;font:16px/1.7 system-ui}}h1,b{{color:#006f65}}section{{padding:16px 22px;margin:12px 0;background:white;border-radius:12px}}td,th{{padding:6px 14px;border-bottom:1px solid #dae3e6;text-align:left}}video{{width:100%}}small{{overflow-wrap:anywhere}}</style>
  C4 VAULT　/　LOCAL ANALYSIS　·　{esc(folder.name)}
  <h1>行車片段分析</h1><section><b>有效車況 {len(data['car'])} 筆　平均 {speed} km/h　事件 {len(ev)} 件</b>
  <p>{esc(' '.join(notes))}</p>回放取樣影格 {esc(fmt(sync))}，f 前視、e 廣角、d 車內。可用執行後端 {esc(provider)}，不代表每層均使用 GPU。</section>
  {panel}{curve_html}<section><h2>導航與控制</h2>PRE 限速發布 {stat('PRE 限速發布')}　ATC 指引 {stat('ATC 指引')}　ATC 音效提示 {stat('ATC 音效提示')}　NOO 讀出套用 {stat('NOO 讀出套用')}
  <p>導航樣本 {len(data['nav'])}，NOO 有效讀出 {sum(bool(x[1]) for x in data['noo'])}。零值可能是欄位未記錄。提示、模型讀出及車速變化無法單獨證明車控因果。trace.csv 提供目標、轉向、控制啟用、模型讀出與實速。</p></section>
  <section><h2>旁車及雷達交叉檢查</h2>影像側區命中 {len(hits)} 筆，前後 0.4 秒同側盲點亮起 {sum(h[4] for h in hits)} 筆，後角距離欄有值 {sum(h[6]!='' for h in hits)} 筆。左右依畫面分區，前視與廣角各自取樣，可能重複。combined 包含融合來源。未亮不等於雷達漏檢。這張表僅計前視、廣角。側窗結果另見 VSM。
  <p>CAN 訊框（匯流排 / ID） {esc(fmt(counts))}。cross.csv 依 0.5 秒區間對照影像命中與其他時段的位元組變動次數，未控制車速等干擾，不能據此認定 ID 用途。</p></section>
  <section><h2>事件時間線</h2>windows.csv 列出事件前 2 秒至後 4 秒的速度、加速度與轉向幅度。每段獨立篩查。近直線候選為 4 秒內去中心後超過 ±0.8° 且至少四次換向，排除方向燈與駕駛施力。彎道候選依車速乘偏航率、縱向加速度變動；僅供覆核。<table><tr><th>秒</th><th>事件</th><th>km/h</th><th>3 秒後速差</th></tr>{timeline}</table></section>
  <h2>關鍵影像</h2>""" + ''.join(f'<p id="{p.name}">{'VSM 側窗異常　' if p.name.startswith('vsm-') else ''}{p.name}</p><video controls preload="none" src="{p.name}"></video>' for p in clips)
  (out/'Report.html').write_text(body,encoding='utf-8')
  start=round(data['clock'][0][1]-data['clock'][0][0]+base) if data['clock'] else 0
  meta=dict(Start=start,End=bool(data['boundary'] and data['boundary'][-1][1]=='endOfRoute'),Events=len(ev),Clips=len(clips),VSM=bool(args.vsm and sync.get('d')),VSMEvents=len(vsm_events),VSMClips=len(special))
  (out/'TripSegment.json').write_text(json.dumps(meta),encoding='utf-8')
  artifacts=[p for p in out.iterdir() if p.name!='Replay.mp4']
  package(out,artifacts,report/'C4-Share.zip')
  for f in list(out.iterdir()):f.replace(report/f.name)
  for f in list(report.glob('vsm-*.csv')):
   if not side_review and f.name in ('vsm-samples.csv','vsm-tracks.csv','vsm-events.csv'):f.unlink()
  for f in list(report.glob('clip-*.mp4'))+list(report.glob('vsm-*.mp4'))+[report/'Replay.mp4']:
   if not (out/f.name).exists() and f.exists() and ((f.name=='Replay.mp4' and not length) or (f.name!='Replay.mp4' and f.name not in [p.name for p in clips])):
    if f.name=='Replay.mp4' or re.fullmatch(r'(?:vsm|clip)-\d\d-\d+\.\ds.mp4',f.name):f.unlink()
  log(f'完成 {folder.name} · {len(ev)} 事件 · {len(clips)} 影片 · {provider}')
if __name__=='__main__':
 ap=argparse.ArgumentParser();ap.add_argument('folder');ap.add_argument('--dm',action='store_true');ap.add_argument('--vsm',default='');ap.add_argument('--device',type=int,default=0)
 args=ap.parse_args();process(Path(args.folder),args)
