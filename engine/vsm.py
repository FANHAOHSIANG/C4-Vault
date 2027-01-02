"""Read-only review of physical left/right windows. No control or network I/O."""
from pathlib import Path
import base64, bisect, hashlib, html, json, math, sys
from collections import Counter
import numpy as np

MODEL = '00247ede5159dff9a0768c171095711d40f1ee109ac7b5e24adce344fe4ba6f9'
SIDES = ('left', 'right')
LABELS = {'growth':'旁車影像變大', 'gap':'原廠盲點訊號空窗',
          'vision_only':'原廠未提示候選', 'oem_only':'側窗未辨識候選'}
MAX_STEP = .32
HOLD = .6

def read_config(folder, expected):
    p = folder.parent / 'C4-Analysis' / 'VSM-windows.json'
    if not expected or p.is_symlink() or not p.is_file() or p.stat().st_size > 32768:
        raise ValueError('側窗校正不存在，請先在本機分析中心校正')
    raw = p.read_bytes()
    if hashlib.sha256(raw).hexdigest() != expected:
        raise ValueError('側窗校正已變更，請重試')
    return json.loads(raw)

def regions(cfg):
    import cv2 as cv
    w,h = cfg['width'], cfg['height']
    if cfg.get('coordinate_space') != 'physical_sides_raw_dm_v1' or cfg.get('confirmed') is not True:
        raise ValueError('請確認車身左右側與隱私遮罩')
    if not all(type(x) is int and 128 <= x <= 4096 and x%2 == 0 for x in (w,h)):
        raise ValueError('不支援的校正解析度')
    used = np.zeros((h,w),np.uint8)
    shapes, centers = [], []
    def points(arr):
        a = np.asarray(arr, np.float64)
        if a.ndim!=2 or a.shape[1]!=2 or not 3<=len(a)<=64 or not np.isfinite(a).all() or (a<0).any() or (a>=[w,h]).any():
            raise ValueError('側窗多邊形無效')
        return a.astype(np.int32)
    excluded = np.zeros_like(used)
    for extra in cfg.get('exclude') or []:
        cv.fillPoly(excluded,[points(extra)],255)
    for side in SIDES:
        poly = points(cfg[side])
        x,y,a,b = cv.boundingRect(poly)
        mask = np.zeros_like(used)
        cv.fillPoly(mask,[poly],255)
        if a>.55*w or cv.contourArea(poly) < .003*w*h or np.any(used & mask):
            raise ValueError('側窗過小、過寬或重疊，請重畫')
        centers.append((x+a/2)/w)
        used |= mask
        mask[excluded>0] = 0
        mask = cv.erode(mask, np.ones((5,5),np.uint8), borderType=cv.BORDER_CONSTANT, borderValue=0)
        if np.count_nonzero(mask)<.002*w*h:
            raise ValueError('遮罩後側窗範圍不足')
        shapes.append((x,y,a,b,mask[y:y+b,x:x+a].copy()))
    if min(centers)>.4 or max(centers)<.6:
        raise ValueError('需在影像兩側分別圈窗')
    return (w,h),shapes

def crop(frame, region):
    import cv2 as cv
    x,y,w,h,mask = region
    return cv.bitwise_and(frame[y:y+h,x:x+w],frame[y:y+h,x:x+w],mask=mask)

def preview(path):
    import cv2 as cv
    cap = cv.VideoCapture(str(path))
    try:
        ok, frame = cap.read()
        if not ok: raise ValueError('無可讀影格')
        h,w = frame.shape[:2]
        if not (128<=w<=4096 and 128<=h<=4096): raise ValueError('影像尺寸無效')
        if w>1280: frame=cv.resize(frame,(1280,round(1280*h/w)),interpolation=cv.INTER_AREA)
        ok, encoded=cv.imencode('.jpg',frame,[cv.IMWRITE_JPEG_QUALITY,87])
        if not ok: raise ValueError('預覽失敗')
        print(json.dumps(dict(width=w,height=h,jpeg=base64.b64encode(encoded).decode('ascii'))))
    finally:
        cap.release()

class Scorer:
    """V-ASM adjacent_car classifier. Its window-wide score is not a vehicle box."""
    def __init__(self, device):
        import onnxruntime as ort
        p=Path(__file__).with_name('v_asm_model.onnx')
        if hashlib.sha256(p.read_bytes()).hexdigest()!=MODEL:
            raise ValueError('V-ASM 模型校驗失敗')
        opt=ort.SessionOptions()
        opt.intra_op_num_threads=2
        opt.enable_mem_pattern=False
        opt.execution_mode=ort.ExecutionMode.ORT_SEQUENTIAL
        self.cpu=lambda:ort.InferenceSession(str(p),sess_options=opt,providers=['CPUExecutionProvider'])
        name='DmlExecutionProvider' if sys.platform=='win32' else 'CoreMLExecutionProvider'
        self.net=None
        if device>=0 and name in ort.get_available_providers():
            provider=(name,{'device_id':str(device)}) if sys.platform=='win32' else name
            try: self.net=ort.InferenceSession(str(p),sess_options=opt,providers=[provider,'CPUExecutionProvider'])
            except Exception: pass
        if self.net is None: self.net=self.cpu()
    def score(self, im):
        import cv2 as cv
        a=cv.resize(im,(352,256))[:,:,::-1].astype(np.float32)/255.
        inp={'images':np.ascontiguousarray(a.transpose(2,0,1)[None])}
        try: out=self.net.run(None,inp)[0]
        except Exception:
            self.net=self.cpu()
            out=self.net.run(None,inp)[0]
        if out.shape!=(1,299,6) or not np.isfinite(out).all():
            raise ValueError('V-ASM 輸出格式不符')
        p=float(out[0,np.rint(out[0,:,5])==0,4].max(initial=0.))
        if not 0<=p<=1: raise ValueError('V-ASM 分數異常')
        return p

def overlap(a,b):
    x,y,w,h=a; u,v,s,t=b
    area=max(0,min(x+w,u+s)-max(x,u))*max(0,min(y+h,v+t)-max(y,v))
    return area/max(1,w*h+s*t-area)

class Tracker:
    """Short-lived local IDs, independent per physical side and segment."""
    def __init__(self):
        self.tracks={}
        self.next_id=1
    def step(self,t,detections):
        self.tracks={k:v for k,v in self.tracks.items() if 0<t-v[-1][0]<=MAX_STEP}
        matched=set()
        outputs=[]
        for box,category,score in sorted(detections,key=lambda b:-b[2]):
            iou,k=max(((overlap(hist[-1][1],box),k) for k,hist in self.tracks.items()
                       if k not in matched and hist[-1][2]==category),default=(0,None))
            if iou<.25:
                k=self.next_id
                self.next_id+=1
                self.tracks[k]=[]
            matched.add(k)
            hist=self.tracks[k]
            hist.append((t,box,category))
            while hist and t-hist[0][0]>1.21: hist.pop(0)
            areas=[b[2]*b[3] for _,b,_ in hist]
            growth=areas[-1]/max(1,areas[0])
            up=(len(hist)>=4 and t-hist[0][0]>=.55 and growth>=1.40 and
                sum(a2>a1 for a1,a2 in zip(areas,areas[1:]))>=3)
            outputs.append((k,box,category,score,round(growth,3),up))
        return outputs

def runs(rows, condition, step=MAX_STEP):
    group=[]
    for row in rows:
        if group and (not 0<row['s']-group[-1]['s']<=step or not condition(row)):
            yield group
            group=[]
        if condition(row): group.append(row)
    if group: yield group

def oem_runs(visual,car,base,side):
    # Keep the edges of a 630 ms dropout even when only three sampled frames fall inside.
    # Both ends of the interval must have synchronized visual evidence of the same state.
    if car is None:
        yield visual
        return
    first = bisect.bisect_left(car,(base+visual[0]['s']-.00005,))
    last = bisect.bisect_left(car,(base+visual[-1]['s']+.00005,),lo=first)
    j=7 if side=='L' else 8
    points=({'s':round(c[0]-base,5),'oem':int(c[j]) if c[11] else None} for c in car[first:last])
    yield from runs(points,lambda row:row['oem'] is not None,step=.10001)

def detect_events(samples,car=None,base=0.):
    events=[]
    for side,rows in samples.items():
        def add(kind,group,ident=''):
            events.append((group[0]['s'],group[-1]['s'],side,kind,ident))
        for ident in sorted({n for row in rows for n in row['growing']}):
            for part in runs(rows,lambda row:ident in row['growing']):
                add('growth',part,ident)
        # Require actual synchronized and split OEM samples, never a fused signal.
        for active in (True,False):
            for visual in runs(rows,lambda r:r['oem'] is not None and bool(r['active'])==active):
                if visual[-1]['s']-visual[0]['s']+1e-6<HOLD: continue
                for group in oem_runs(visual,car,base,side):
                    i=0
                    while i<len(group):
                        if bool(group[i]['oem'])==active:
                            i+=1
                            continue
                        a=i
                        while i<len(group) and bool(group[i]['oem'])!=active: i+=1
                        start=group[a]['s']
                        end=group[min(i,len(group)-1)]['s']
                        if end-start+1e-6 < HOLD: continue
                        kind='oem_only' if not active else ('gap' if a and i<len(group) else 'vision_only')
                        events.append((start,end,side,kind,''))
    return sorted(events)

def clip_ranges(events,length):
    # Keep every interval. Overlapping windows share one clip, outside the general six-clip quota.
    spans=[]
    for start,end,*_ in sorted(events):
        a,b=max(0,start-3),min(length,end+4)
        if a>=b: continue
        if spans and a<=spans[-1][1]+.05: spans[-1][1]=max(b,spans[-1][1])
        else: spans.append([a,b])
    return [(a,b,f'vsm-{i:02d}-{a:.1f}s.mp4') for i,(a,b) in enumerate(spans,1)]

class Review:
    def __init__(self, cfg, device, yolo, nearest):
        import cv2 as cv
        self.shape,self.regions=regions(cfg)
        self.scorer=Scorer(device)
        self.yolo=yolo
        self.nearest=nearest
        self.trackers=[Tracker(),Tracker()]
        self.states=[0,0]
        self.active=[False,False]
        self.rows={'L':[],'R':[]}
        self.boxes=[]
        self.last=-10.
        self.last_index=-1
        self.views=None
        self.face=cv.CascadeClassifier(str(Path(cv.data.haarcascades)/'haarcascade_frontalface_default.xml'))
        if self.face.empty(): raise ValueError('找不到人臉遮罩模型')
    def redact(self,im):
        import cv2 as cv
        im=cv.resize(im,(352,256),interpolation=cv.INTER_AREA)
        for x,y,w,h in self.face.detectMultiScale(cv.cvtColor(im,cv.COLOR_BGR2GRAY),1.14,4,minSize=(22,22)):
            im[max(0,y-h//3):y+4*h//3,max(0,x-w//3):x+4*w//3]=0
        return im
    def step(self,frame,idx,ts,base,car,aligned):
        import cv2 as cv
        if frame.shape[1::-1]!=self.shape:
            raise ValueError('DM 解析度與校正不符，未輸出車內畫面，請重新圈窗')
        if ts-self.last<.16 or idx==self.last_index: return self.views
        if ts-self.last>MAX_STEP:
            self.states=[0,0]; self.active=[False,False]
        self.last=ts; self.last_index=idx
        s=max(0.,round(ts-base,4))
        carrow=self.nearest(car,ts,.09) if aligned else None
        tiles=[]
        for j,side in enumerate('LR'):
            masked=crop(frame,self.regions[j])
            im=self.redact(masked)
            prob=self.scorer.score(im)
            self.states[j]=max(0,min(2,self.states[j]+(1 if prob>=.85 else -1)))
            if self.states[j]!=1: self.active[j]=self.states[j]==2
            boxes=[]
            for _,cls,score,x,y,w,h in self.yolo.find(im,window=True):
                l,t=max(x,0),max(y,0)
                ww,hh=min(x+w,352)-l,min(y+h,256)-t
                if ww>=12 and hh>=12: boxes.append(((l,t,ww,hh),cls,score))
            tracks=self.trackers[j].step(ts,boxes)
            oem=int(carrow[7+j]) if carrow and carrow[11] else None
            source='OEM' if oem is not None else 'combined' if carrow else 'unsynced'
            distance=carrow[9+j] if carrow else 0.
            rear=round(distance,3) if math.isfinite(distance) and .01<abs(distance)<150 else ''
            self.rows[side].append(dict(rear=rear,kph=round(carrow[1],2) if carrow else '',s=s,idx=idx,score=round(prob,4),active=int(self.active[j]),oem=oem,
                source=source,car_dt=round(carrow[0]-ts,4) if carrow else '',
                tracks=' '.join(side+str(t[0]) for t in tracks),growing=[t[0] for t in tracks if t[5]]))
            for key,(x,y,w,h),cls,conf,growth,up in tracks:
                self.boxes.append([s,side,side+str(key),cls,conf,x,y,w,h,growth,int(up)])
                color=(32,168,255) if up else (106,244,152)
                cv.rectangle(im,(x,y),(x+w-1,y+h-1),color,2)
                cv.putText(im,f'{side}{key} {conf:.2f}',(x,max(y,16)),cv.FONT_HERSHEY_SIMPLEX,.47,color,1,cv.LINE_AA)
            tile=np.full((360,320,3),(26,21,17),np.uint8)
            tile[54:287]=cv.resize(im,(320,233))
            text=('LEFT' if not j else 'RIGHT')+f'   V-ASM {prob:.2f}'
            cv.putText(tile,text,(10,34),0,.60,(70,184,255) if self.active[j] else (232,235,238),2,cv.LINE_AA)
            cv.putText(tile,'OEM '+('ON' if oem else 'OFF' if oem==0 else 'N/A')+'    '+str(len(tracks))+' tracks',(10,321),0,.58,(225,236,247),1,cv.LINE_AA)
            tiles.append(tile)
        self.views=np.hstack(tiles)
        return self.views

    def finish(self,out,tab,length,car,base):
        rows=[(r['s'],side,r) for side in self.rows for r in self.rows[side]]
        events=detect_events(self.rows,car,base)
        spans=clip_ranges(events,length)
        tab(out/'vsm-samples.csv','s side dm_frame vasm_score confirmed oem_bsd source car_dt_s track_ids speed_kph rear_long_raw',
            [[s,side,r['idx'],r['score'],r['active'],r['oem'],r['source'],r['car_dt'],r['tracks'],r['kph'],r['rear']] for s,side,r in sorted(rows,key=lambda x:x[:2])])
        tab(out/'vsm-tracks.csv','s side track_id category confidence x y width height area_ratio growth_candidate',self.boxes)
        body=[]
        for start,end,side,kind,ident in events:
            clip=next((name for a,b,name in spans if a<=start<=b),'')
            body.append([start,end,round(end-start,3),side,LABELS[kind],side+str(ident) if ident else '',clip])
        tab(out/'vsm-events.csv','start_s end_s duration_s side event track_id clip',body)
        counts=Counter(r['source'] for _,_,r in rows)
        table=''.join(f'<tr><td>{label}</td><td>{len(group)}</td><td>{sum(r["active"] for r in group)}</td><td>{sum(r["oem"] is not None for r in group)}</td><td>{sum(e[2]==key for e in events)}</td></tr>' for (key,group),label in zip(self.rows.items(),('左','右')))
        links=''.join(f'<li><a href="#{clip}">{start:.1f}–{end:.1f} 秒</a>　{"左" if side=="L" else "右"}側　{kind} {track}</li>' for start,end,_,side,kind,track,clip in body)
        status='缺少對時或獨立原廠訊號，無法判別盲點空窗。' if not counts['OEM'] else '只比較時間誤差 90 ms 內、來源獨立的原廠盲點訊號。'
        if not rows: status='未讀到有效側窗影格，沒有進行比較。'
        panel=f'''<section id="vsm"><h2>VSM 側窗覆核</h2><b>{len(body)} 件候選　{len(spans)} 支異常短片</b>
        <p>{status} 融合訊號 {counts['combined']} 筆，缺少對時 {counts['unsynced']} 筆。</p>
        <table><tr><th>車側</th><th>取樣</th><th>視覺提示</th><th>原廠可比</th><th>候選</th></tr>{table}</table><ul>{links}</ul>
        <p>每秒約 5 次離線重算。V-ASM 分數表示側窗有鄰車的可能性。YOLOX 框號只在本段同一側追蹤。框面積放大 40% 可能來自角度變化，不能估計實際車距。盲點不一致以車況日誌計時，至少持續 0.6 秒才列出，未亮不代表漏判。後角雷達縱向欄位只供參考，無法推算橫向距離。</p>
        <small>vsm-samples.csv · vsm-tracks.csv · vsm-events.csv　{html.escape(', '.join(self.scorer.net.get_providers()))}</small></section>'''
        return events,spans,panel

if __name__=='__main__':
    if len(sys.argv)==3 and sys.argv[1]=='--preview': preview(Path(sys.argv[2]))
    elif sys.argv[1:]==['--validate']: regions(json.load(sys.stdin))
    else: raise SystemExit('invalid mode')
