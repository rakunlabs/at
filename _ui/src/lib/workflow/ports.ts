// Kaykay keys handles by node + id, without direction. Keep its input identity
// unique while preserving the backend's existing bidirectional `data` contract.
const sharedDataPorts = new Set(['edit_fields', 'filter', 'aggregate', 'wait', 'gate']);
// These steps draw their "data" input as "input"; the engine accepts both.
const drawnAsInput = new Set(['loop', 'conditional', 'template']);
export function canvasInputHandle(type: string, handle: string): string {
  if (drawnAsInput.has(type) && handle === 'data') return 'input';
  return sharedDataPorts.has(type) && handle === 'data' ? 'data_in' : handle;
}
export function storedInputHandle(type: string, handle: string): string {
  return sharedDataPorts.has(type) && handle === 'data_in' ? 'data' : handle;
}

// Outputs the canvas draws as "output" although their documented name differs.
// Both run the same, but an edge naming a handle the canvas does not have is
// not drawn, which is how graphs written by agents or the API lost their lines.
const drawnAsOutput: Record<string, string> = { input: 'data', log: 'data', template: 'text' };
export function canvasOutputHandle(type: string, handle: string): string {
  return drawnAsOutput[type] === handle ? 'output' : handle;
}
