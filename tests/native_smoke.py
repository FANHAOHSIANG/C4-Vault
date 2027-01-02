"""Exercise the desktop app's analyzer and real local media tools with fabricated data only."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_vsm import synthetic

root = Path(__file__).resolve().parents[1]
with tempfile.TemporaryDirectory() as work:
    synthetic(Path(work)/'test--0')
    env = dict(os.environ, C4_VSM_FIXTURE=work, C4_PY=sys.executable)
    subprocess.run(['go', 'test', '-count=1', '-v', '-timeout', '5m', '-run', '^TestVSM', '.'],
                   cwd=root/'win' if os.name=='nt' else root, env=env, check=True)
