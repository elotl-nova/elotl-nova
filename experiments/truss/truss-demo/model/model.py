# Copyright The Nova Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# SPDX-License-Identifier: Apache-2.0

import os

POSITIVE = {"good", "great", "love", "excellent", "happy", "fast", "nice"}
NEGATIVE = {"bad", "terrible", "hate", "awful", "sad", "slow", "broken"}


class Model:
    def __init__(self, **kwargs):
        pass

    def load(self):
        pass

    def predict(self, model_input):
        words = str(model_input.get("text", "")).lower().split()
        score = sum(w in POSITIVE for w in words) - sum(w in NEGATIVE for w in words)
        return {
            "label": "positive" if score > 0 else "negative" if score < 0 else "neutral",
            "score": score,
            # Set via the downward API; shows which kind workload cluster served the request.
            "node": os.environ.get("NODE_NAME", "unknown"),
        }
