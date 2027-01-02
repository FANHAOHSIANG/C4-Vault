"""Deterministic local replay tests. All coordinates, timelines and signal values are fixtures."""
import os,sys,json,zipfile,hashlib,subprocess,tempfile,unittest,types,csv
from pathlib import Path
import numpy as np
import cv2 as cv
import imageio_ffmpeg
import zstandard as zstd
sys.path.insert(0,str(Path(__file__).resolve().parents[1]/'engine'))
import analyze,vsm

def calibration():
    return dict(width=960,height=480,coordinate_space='physical_sides_raw_dm_v1',confirmed=True,
        left=[[30,90],[381,90],[381,345],[30,345]],right=[[590,90],[941,90],[941,345],[590,345]],
        exclude=[[[630,100],[691,100],[691,177],[630,177]]])

def synthetic(folder,bus=None,split=True,timed=True):
    folder.mkdir(exist_ok=True,parents=True)
    root=folder.parent/'C4-Analysis'
    root.mkdir(exist_ok=True)
    b=json.dumps(calibration(),separators=(',',':')).encode()
    (root/'VSM-windows.json').write_bytes(b)
    frames=[]
    for i in range(84):
        t=round(1e9*(90+i/20))
        def ev(name):
            e=analyze.LOG.Event.new_message(logMonoTime=t,valid=True)
            obj=e.init(name)
            return e,obj
        e,c=ev('carState')
        c.canValid=True
        c.vEgo=16
        c.blindspotSplitSourcesValid=split
        c.leftBlindspotOem=i<24 or i>=52
        c.rightBlindspotOem=16<=i<64
        c.leftBlindspot=True
        frames.append(e.to_bytes())
        if timed:
            e,idx=ev('driverEncodeIdx')
            idx.timestampSof=t
            idx.segmentId=i
            frames.append(e.to_bytes())
        if i==0:
            e,c=ev('clocks')
            c.wallTimeNanos=1798761600000000000
            frames.append(e.to_bytes())
    e,s=ev('sentinel')
    s.type='endOfRoute'
    frames.append(e.to_bytes())
    (folder/'rlog.zst').write_bytes(zstd.ZstdCompressor().compress(b''.join(frames)))
    # A magenta interior is an easily detected privacy canary. No real cabin data.
    frame=np.full((480,960,3),(246,0,246),np.uint8)
    frame[90:346,590:942]=(28,50,40)
    frame[100:178,630:692]=(246,0,246)
    frame[90:346,30:382]=(56,60,50)
    if bus:
        im=cv.imread(str(bus))
        frame[90:346,30:382]=cv.resize(im[230:730,150:680],(352,256))
    cmd=[imageio_ffmpeg.get_ffmpeg_exe(),'-loglevel','error','-y','-f','rawvideo','-pixel_format','bgr24',
         '-video_size','960x480','-framerate','20','-i','-','-vcodec','libx265','-pix_fmt','yuv420p','-preset','ultrafast',
         '-crf','16','-x265-params','pools=2:frame-threads=1:log-level=error','-f','hevc',str(folder/'dcamera.hevc')]
    subprocess.run(cmd,input=frame.tobytes()*84,check=True)
    return hashlib.sha256(b).hexdigest()

class TestVSM(unittest.TestCase):
    def test_polygon_exclusion_and_bad_inputs(self):
        c=calibration()
        dim,r=vsm.regions(c)
        self.assertEqual(dim,(960,480))
        im=np.full((480,960,3),215,np.uint8)
        a=vsm.crop(im,r[1])
        self.assertTrue((a[20:80,48:92]==0).all())
        self.assertTrue((a[150,150]==215).all())
        for key,value in [('width',959),('right',c['left']),('confirmed',False),('coordinate_space','mirror'),('left',[[1,1],[3,2],[7,8]]),('right',[[80,-2],[0,0],[1,1]])]:
            with self.assertRaises(ValueError):vsm.regions(dict(c,**{key:value}))
    def test_tracking_approach_and_reset(self):
        t=vsm.Tracker()
        for j in range(5):
            out=t.step(j*.2,[((20,20,70+j*6,60+j*6),2,.92),((200,70,55,35),7,.77)])
        self.assertTrue(out[0][-1])
        self.assertFalse(out[1][-1])
        self.assertEqual([x[0] for x in out],[1,2])
        self.assertEqual(t.step(2,[((20,20,90,80),2,.9)])[0][0],3)
    def test_exclusive_signals_and_data_holes(self):
        def obs(n,o,active=True):
            return dict(s=n/5,oem=o,active=active,growing=[])
        def kinds(rows):
            return [x[3] for x in vsm.detect_events({'L':rows})]
        self.assertEqual(kinds([obs(n,n in (0,6)) for n in range(7)]),['gap'])
        self.assertEqual(kinds([obs(n,0) for n in range(5)]),['vision_only'])
        self.assertEqual(kinds([obs(n,1,False) for n in range(5)]),['oem_only'])
        self.assertFalse(kinds([obs(n,None) for n in range(8)]))
        self.assertFalse(kinds([obs(n,0) for n in (0,1,2,5,6,7)]))
        self.assertFalse(kinds([obs(0,0),obs(1,0),obs(2,1),obs(3,1)]))
        grow=[dict(obs(0,None),growing=[1]),dict(obs(1,None),growing=[1])]
        self.assertEqual(kinds(grow),['growth'])
    def test_630ms_gap_between_visual_samples(self):
        def fixture(i):
            # t=0.23 through t=0.86. Only three 5 Hz frames see the loss of signal.
            return (90+i/100,0,0,0,0,0,0,i<23 or i>=86,False,0,0,True)
        car=[fixture(i) for i in range(121)]
        samples={'L':[dict(s=n/5,oem=int(car[n*20][7]),active=True,growing=[]) for n in range(7)]}
        self.assertEqual(vsm.detect_events(samples,car,90),[(.23,.86,'L','gap','')])
        self.assertFalse(vsm.detect_events(samples,car[:41]+car[62:],90))
        car[54]=car[54][:-1]+(False,)
        self.assertFalse(vsm.detect_events(samples,car,90))
    def test_clips_include_all_windows(self):
        e=[(i,i+1,'L','gap','') for i in (0,3,13,23,33,43,53,63,73,85)]
        spans=vsm.clip_ranges(e,87)
        self.assertEqual(len(spans),9)
        self.assertEqual(spans[-1][1],87)
        self.assertTrue(all(any(a<=t<=f<=b for a,b,_ in spans) for t,f,*_ in e))
    def test_no_raw_dm_fallback(self):
        with tempfile.TemporaryDirectory() as d:
            seg=Path(d)/'test--0';sha=synthetic(seg)
            with self.assertRaisesRegex(ValueError,'不可'):
                analyze.process(seg,types.SimpleNamespace(dm=True,vsm=sha,device=-1))
            with self.assertRaises(ValueError):vsm.read_config(seg,'0'*64)
            meta=calibration();meta['height']=512
            raw=json.dumps(meta).encode()
            (seg.parent/'C4-Analysis/VSM-windows.json').write_bytes(raw)
            analyze.process(seg,types.SimpleNamespace(dm=False,vsm=hashlib.sha256(raw).hexdigest(),device=-1))
            target=Path(d)/'C4-Analysis/test--0'
            self.assertFalse((target/'Replay.mp4').exists())
            self.assertIn('解析度不符',(target/'Report.html').read_text())
            (seg/'dcamera.hevc').unlink()
            analyze.process(seg,types.SimpleNamespace(dm=False,vsm=sha,device=-1))
            self.assertIn('缺少可用 DM',(target/'Report.html').read_text())
    def test_h265_report_and_mask(self):
        with tempfile.TemporaryDirectory() as d:
            self.replay(Path(d),None)
    def replay(self,root,bus,timed=True,split=True):
        folder=root/'test--0'
        digest=synthetic(folder,bus,split,timed)
        analyze.process(folder,types.SimpleNamespace(dm=False,vsm=digest,device=-1))
        target=root/'C4-Analysis/test--0'
        with (target/'vsm-samples.csv').open(encoding='utf-8-sig') as f: rows=list(csv.DictReader(f))
        with (target/'vsm-events.csv').open(encoding='utf-8-sig') as f: events=list(csv.DictReader(f))
        self.assertTrue(all(len([r for r in rows if r['side']==s])>=18 for s in 'LR'))
        if timed and split:
            self.assertIn('側窗未辨識候選',[e['event'] for e in events])
            if bus:
                self.assertIn('原廠盲點訊號空窗',[e['event'] for e in events])
                self.assertTrue(any(r['track_ids'] and r['side']=='L' for r in rows))
        else:
            self.assertFalse(any(r['oem_bsd'] for r in rows))
            self.assertFalse([e for e in events if e['event']!='旁車影像變大'])
        with zipfile.ZipFile(target/'C4-Share.zip') as z:
            self.assertIsNone(z.testzip())
            self.assertTrue(all(e['clip'] in z.namelist() for e in events))
            self.assertFalse(any(p.endswith(('.hevc','Replay.mp4','.jpg','windows.json','.zst')) for p in z.namelist()))
            self.assertIn('vsm-tracks.csv',z.namelist())
        for name in [target/'Replay.mp4',*target.glob('*.mp4')]:
            vid=cv.VideoCapture(str(name))
            self.assertTrue(vid.isOpened())
            n=0
            while True:
                ok,frame=vid.read()
                if not ok:break
                n+=1
                b,g,r=cv.split(frame[360:,:640])
                self.assertLess(int(((b>165)&(r>165)&(g<70)).sum()),16)
            vid.release()
            self.assertGreater(n,0)
        return target
    def test_fused_and_missing_timestamps(self):
        for timed,split in ((False,True),(True,False)):
            with tempfile.TemporaryDirectory() as d:self.replay(Path(d),None,timed,split)
    @unittest.skipUnless(os.getenv('C4_VEHICLE_TEST_IMAGE'),'optional local vehicle fixture')
    def test_vehicle_onnx(self):
        with tempfile.TemporaryDirectory() as d:self.replay(Path(d),os.environ['C4_VEHICLE_TEST_IMAGE'])

if __name__=='__main__': unittest.main(verbosity=2)
