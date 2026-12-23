<div class="space-y-3 text-xs leading-relaxed text-dark-text-secondary">
  <p>Closes the nearest Loop before it. Connect the last step of the Loop to <span class="font-mono">item</span>; everything after Collect runs once.</p>
  <ul class="space-y-1">
    <li><span class="font-mono text-dark-text">results</span>: the value of each item, in the order of the list. Items that sent nothing (filtered out, inactive or failed) are left out.</li>
    <li><span class="font-mono text-dark-text">errors</span>: failed items as <span class="font-mono">{'{ index, message, node_id }'}</span>. Filled when the Loop continues after a failure.</li>
    <li><span class="font-mono text-dark-text">count</span>: the number of results.</li>
  </ul>
  <p>An empty list gives empty results, so the steps after it still run.</p>
</div>
