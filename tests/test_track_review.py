import sys,unittest,tempfile
from collections import defaultdict
from pathlib import Path
from types import SimpleNamespace as N
sys.path.insert(0,str(Path(__file__).resolve().parents[1]/'engine'))
import track_review as tr
class Review(unittest.TestCase):
 def test_candidates(self):
  a=tr.Inventory()
  for src,n in [(0,8),(2,32),(129,32)]:
   for j in range(10):
    a.feed(j*.04,N(src=src,address=0x180,dat=bytes([j])*n))
  z=list(a.rows())
  self.assertEqual([r[-1] for r in z],['mismatch','match'])
  self.assertEqual(z[1][5:8],[25.0,40,9])
 def test_gap(self):
  def frames(key=7,jump=0,drop=False,change=False):
   for j in range(15):
    if 4<=j<10:
     if not drop:yield (j*.05,())
    else:
     yield (j*.05,((7 if j<4 else key,'L' if j<4 or not change else 'C',27-j*.05+(jump if j>=10 else 0),-1),))
  for f in (frames(9),frames(jump=15),frames(drop=True)):self.assertFalse(list(tr.interruptions(f)))
  self.assertEqual(len(list(tr.interruptions(frames(change=True)))),1)
  data=dict(published_tracks=list(frames()),lead=[(0,False),(.2,True),(.3,True)])
  events=[];files={}
  tr.report(tr.Inventory(),data,0,Path('.'),events,lambda p,h,r:files.update({p.name:r}))
  self.assertEqual(len(events),2)
  self.assertEqual(files['track-gaps.csv'][0][2],300)
if __name__=='__main__':unittest.main()
