import React from 'react';
import type { AssetEnvelope, ModelProbeResponse } from '../../types/prism';
import { ModelSpecInspector } from './ModelSpecInspector';
import { HarnessSpecInspector } from './HarnessSpecInspector';
import { PromptSpecInspector } from './PromptSpecInspector';
import { ContextSpecInspector } from './ContextSpecInspector';
import { ToolsetSpecInspector } from './ToolsetSpecInspector';
import { MCPSpecInspector } from './MCPSpecInspector';
import { NetProfileInspector } from './NetProfileInspector';
import { BenchmarkSpecInspector, type BenchmarkDocTab } from './BenchmarkSpecInspector';

export interface AssetSpecInspectorProps {
  asset: AssetEnvelope;
  probeResult?: ModelProbeResponse | null;
  benchDocTab: BenchmarkDocTab;
  onChangeBenchDocTab: (tab: BenchmarkDocTab) => void;
}

export const AssetSpecInspector: React.FC<AssetSpecInspectorProps> = ({
  asset,
  probeResult,
  benchDocTab,
  onChangeBenchDocTab,
}) => {
  switch (asset.kind) {
    case 'model':
      return <ModelSpecInspector asset={asset} probeResult={probeResult} />;
    case 'harness':
      return <HarnessSpecInspector asset={asset} />;
    case 'prompt':
      return <PromptSpecInspector asset={asset} />;
    case 'context':
      return <ContextSpecInspector asset={asset} />;
    case 'toolset':
      return <ToolsetSpecInspector asset={asset} />;
    case 'mcp':
      return <MCPSpecInspector asset={asset} />;
    case 'net_profile':
      return <NetProfileInspector asset={asset} />;
    case 'benchmark':
      return (
        <BenchmarkSpecInspector
          asset={asset}
          activeTab={benchDocTab}
          onChangeTab={onChangeBenchDocTab}
        />
      );
  }
};
